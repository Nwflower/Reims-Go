package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

// windowsOOBEUnattend is an unattend answer file that suppresses the Windows
// Out-Of-Box Experience (region, keyboard, network, Microsoft account, privacy)
// and creates a local administrator so the guest lands directly on the desktop.
// The UTF-8 BOM makes Windows Setup/OOBE recognize the XML reliably.
// Per Microsoft's "Automate OOBE" docs, the region/language defaults that skip
// the very first "Is this the right country/region?" screen must be in the
// oobeSystem pass using Microsoft-Windows-International-Core (not windowsPE,
// where the component is named ...-WinPE). Putting it in windowsPE makes
// OOBE ignore the answer file and still show the region picker.
const windowsOOBEUnattend = "\xef\xbb\xbf" + `<?xml version="1.0" encoding="utf-8"?>
<unattend xmlns="urn:schemas-microsoft-com:unattend">
  <settings pass="oobeSystem">
    <component name="Microsoft-Windows-International-Core" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <InputLocale>0804:0000804</InputLocale>
      <SystemLocale>zh-CN</SystemLocale>
      <UILanguage>zh-CN</UILanguage>
      <UILanguageFallback>en-US</UILanguageFallback>
      <UserLocale>zh-CN</UserLocale>
    </component>
    <component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS" xmlns:wcm="http://schemas.microsoft.com/WMIConfig/2002/State" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
      <OOBE>
        <HideEULAPage>true</HideEULAPage>
        <HideLocalAccountScreen>true</HideLocalAccountScreen>
        <HideOEMRegistrationScreen>true</HideOEMRegistrationScreen>
        <HideOnlineAccountScreens>true</HideOnlineAccountScreens>
        <HideWirelessSetupInOOBE>true</HideWirelessSetupInOOBE>
        <NetworkLocation>Home</NetworkLocation>
        <ProtectYourPC>3</ProtectYourPC>
      </OOBE>
      <UserAccounts>
        <LocalAccounts>
          <LocalAccount wcm:action="add">
            <Name>reims</Name>
            <DisplayName>reims</DisplayName>
            <Group>Administrators</Group>
            <Password>
              <Value>reims</Value>
              <PlainText>true</PlainText>
            </Password>
          </LocalAccount>
        </LocalAccounts>
      </UserAccounts>
      <AutoLogon>
        <Enabled>true</Enabled>
        <Username>reims</Username>
        <Password>
          <Value>reims</Value>
          <PlainText>true</PlainText>
        </Password>
        <LogonCount>1</LogonCount>
      </AutoLogon>
      <TimeZone>China Standard Time</TimeZone>
    </component>
  </settings>
</unattend>
`

// windowsOOBESystemReg resets the SYSTEM hive's OOBE/setup completion flags
// to "complete", so winlogon/oobeldr no longer re-launches msoobe.exe.
const windowsOOBESystemReg = `Windows Registry Editor Version 5.00

[HKEY_LOCAL_MACHINE\SYSTEM\Setup\Status\ChildCompletion]
"setup.exe"=dword:00000003
"oobeldr.exe"=dword:00000003
"SetupFinalTasks"=dword:00000003

[HKEY_LOCAL_MACHINE\SYSTEM\Setup]
"OOBEInProgress"=dword:00000000
"SetupPhase"=dword:00000000
"SetupType"=dword:00000000
"SystemSetupInProgress"=dword:00000000
`

// windowsOOBESoftwareReg marks OOBE complete, enables legacy skip flags, and
// points Winlogon auto-logon at the built-in Administrator (empty password).
const windowsOOBESoftwareReg = `Windows Registry Editor Version 5.00

[HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Windows\CurrentVersion\OOBE]
"SkipMachineOOBE"=dword:00000001
"SkipUserOOBE"=dword:00000001
"BypassNRO"=dword:00000001

[HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Windows\CurrentVersion\Setup\State]
"ImageState"="IMAGE_STATE_COMPLETE"

[HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon]
"Shell"="explorer.exe"
"Userinit"="C:\\Windows\\system32\\userinit.exe,"
"AutoAdminLogon"="1"
"DefaultUserName"="Administrator"
"DefaultPassword"=""
"AutoLogonCount"="1"
"DefaultDomainName"=""
`

// windowsOOBEMountScript attaches the qcow2 through nbd, locates the NTFS
// system partition, and applies both mechanisms that make Windows skip OOBE:
//  1. unattend.xml in Panther/Sysprep — consumed during a fresh oobeSystem pass;
//  2. offline completion-state injection (SAM + SYSTEM + SOFTWARE hives) —
//     needed when the image has already entered OOBE once, because oobeldr
//     only reads unattend.xml on its first pass and never rescans it later.
//
// Paths are passed as positional parameters ($1 = disk, $2 = xml, $3 = system
// reg, $4 = software reg) rather than environment variables because pkexec
// sanitizes inherited env; this also avoids shell interpolation. A single
// pkexec call performs the whole sequence (one prompt).
const windowsOOBEMountScript = `
set -eu
for tool in qemu-nbd ntfs-3g ntfsfix blkid reged chntpw; do
  command -v "$tool" >/dev/null 2>&1 || { echo "缺少离线工具 $tool，请安装 qemu-utils ntfs-3g chntpw" >&2; exit 1; }
done
modprobe nbd max_part=8 2>/dev/null || true
NBD=""
for i in $(seq 0 15); do
  dev="/dev/nbd$i"
  [ -b "$dev" ] || continue
  [ -s "/sys/block/nbd$i/pid" ] && continue
  NBD="$dev"
  break
done
[ -n "$NBD" ] || { echo "no free nbd device" >&2; exit 1; }
MNT="$(mktemp -d /tmp/reims-oobe-XXXXXX)"
VERIFY="$(mktemp -d /tmp/reims-oobe-verify-XXXXXX)"
cleanup() {
  umount "$MNT" >/dev/null 2>&1 || true
  qemu-nbd -d "$NBD" >/dev/null 2>&1 || true
  rm -f "$VERIFY"/*.reg >/dev/null 2>&1 || true
  rmdir "$VERIFY" >/dev/null 2>&1 || true
  rmdir "$MNT" >/dev/null 2>&1 || true
}
trap cleanup EXIT
qemu-nbd -c "$NBD" "$1"
for i in $(seq 1 40); do
  if ls "${NBD}p"* >/dev/null 2>&1; then break; fi
  sleep 0.25
done
# ntfs-3g silently falls back to read-only when the NTFS volume is marked
# dirty (Windows fast startup / hibernation / unclean shutdown). Verify the
# effective mount option in /proc/mounts before writing anything.
is_rw_mounted() {
  awk -v m="$MNT" '$2 == m { rw = ($4 ~ /(^|,)rw(,|$)/) ? 1 : 0 } END { exit !rw }' /proc/mounts
}
try_mount() {
  mount -t ntfs-3g -o "$1" "$2" "$MNT" >/dev/null 2>&1 && is_rw_mounted
}
FOUND=""
for p in "${NBD}p"*; do
  [ -b "$p" ] || continue
  [ "$(blkid -o value -s TYPE "$p" 2>/dev/null || true)" = "ntfs" ] || continue
  # First try a forced read-write mount (ignores the dirty flag). If Windows
  # was hibernated, clear the dirty flag and drop hiberfil.sys as a fallback.
  if try_mount "rw,force" "$p" && [ -d "$MNT/Windows/System32" ]; then
    FOUND="$p"
    break
  fi
  umount "$MNT" >/dev/null 2>&1 || true
  ntfsfix -d "$p" >/dev/null 2>&1 || true
  if try_mount "rw,force,remove_hiberfile" "$p" && [ -d "$MNT/Windows/System32" ]; then
    FOUND="$p"
    break
  fi
  umount "$MNT" >/dev/null 2>&1 || true
done
[ -n "$FOUND" ] || { echo "Windows 系统分区为只读或无法写入，请先在 Windows 内关闭「快速启动」并正常关机后重试" >&2; exit 1; }

# (1) Answer file for fresh installations / first OOBE pass.
mkdir -p "$MNT/Windows/Panther"
cp -f "$2" "$MNT/Windows/Panther/unattend.xml"
if [ -d "$MNT/Windows/System32/Sysprep" ]; then
  cp -f "$2" "$MNT/Windows/System32/Sysprep/unattend.xml"
fi

# (2) Offline completion-state injection for systems already stuck in OOBE.
CFG="$MNT/Windows/System32/config"
[ -f "$CFG/SAM.reims-bak" ] || cp -a "$CFG/SAM" "$CFG/SAM.reims-bak"
[ -f "$CFG/SYSTEM.reims-bak" ] || cp -a "$CFG/SYSTEM" "$CFG/SYSTEM.reims-bak"
[ -f "$CFG/SOFTWARE.reims-bak" ] || cp -a "$CFG/SOFTWARE" "$CFG/SOFTWARE.reims-bak"

# Enable the built-in Administrator only if it is still disabled/locked.
if chntpw -l "$CFG/SAM" 2>/dev/null | tr -d '\r' | awk -F'|' '$3 ~ /Administrator/ && $5 ~ /dis|lock/ { found=1 } END { exit !found }'; then
  printf '2\nq\ny\n' | chntpw -u Administrator "$CFG/SAM" </dev/null >/dev/null 2>&1 || true
fi

# reged -C -I exits with code 2 even when the import succeeds; tolerate its
# exit status and rely on the read-back verification below instead.
reged -C -I "$CFG/SYSTEM" 'HKEY_LOCAL_MACHINE\SYSTEM' "$3" </dev/null >/dev/null 2>&1 || true
reged -C -I "$CFG/SOFTWARE" 'HKEY_LOCAL_MACHINE\SOFTWARE' "$4" </dev/null >/dev/null 2>&1 || true

# Verify the injected state actually landed before reporting success.
reged -x "$CFG/SYSTEM" 'HKEY_LOCAL_MACHINE\SYSTEM' 'Setup\Status\ChildCompletion' "$VERIFY/child.reg" >/dev/null 2>&1 || true
grep -q '"oobeldr.exe"=dword:00000003' "$VERIFY/child.reg" || { echo "OOBE 完成态写入 SYSTEM 失败" >&2; exit 1; }
reged -x "$CFG/SOFTWARE" 'HKEY_LOCAL_MACHINE\SOFTWARE' 'Microsoft\Windows NT\CurrentVersion\Winlogon' "$VERIFY/wl.reg" >/dev/null 2>&1 || true
grep -q '"DefaultUserName"="Administrator"' "$VERIFY/wl.reg" || { echo "自动登录配置写入 SOFTWARE 失败" >&2; exit 1; }
sync
echo "已写入 unattend.xml 并离线注入 OOBE 完成态 ($FOUND)"
`

// SkipWindowsOOBE injects an unattend answer file plus offline OOBE
// completion-state (registry + built-in Administrator auto-logon) into a
// Windows VM's qcow2 system disk and restarts it, so the next boot lands
// directly on the desktop. The VM is stopped first to release the qcow2 lock.
func (a *App) SkipWindowsOOBE(name string) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	vmDir, conf, err := a.loadLinuxVM(name)
	if err != nil {
		return err
	}
	if linuxVMGuestFamily(name, conf) != driver.GuestFamilyWindows {
		return fmt.Errorf("跳过 OOBE 仅适用于 Windows 虚拟机")
	}
	disk := filepath.Join(vmDir, "disk.qcow2")
	if _, err := os.Stat(disk); err != nil {
		return fmt.Errorf("找不到系统盘 disk.qcow2，物理盘直通的虚拟机暂不支持自动跳过 OOBE")
	}
	if a.linuxVMRunning(vmDir) {
		if err := a.StopLinuxVM(name); err != nil {
			return err
		}
	}
	if err := injectWindowsOOBESkip(disk); err != nil {
		return err
	}
	return a.StartLinuxVM(name)
}

func injectWindowsOOBESkip(diskPath string) error {
	tmpDir, err := os.MkdirTemp("", "reims-oobe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	xmlPath := filepath.Join(tmpDir, "unattend.xml")
	sysRegPath := filepath.Join(tmpDir, "system.reg")
	swRegPath := filepath.Join(tmpDir, "software.reg")
	for _, f := range []struct {
		path    string
		content string
	}{
		{xmlPath, windowsOOBEUnattend},
		{sysRegPath, windowsOOBESystemReg},
		{swRegPath, windowsOOBESoftwareReg},
	} {
		if err := os.WriteFile(f.path, []byte(f.content), 0o644); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	// pkexec sanitizes inherited environment variables, so pass the paths as
	// positional args to sh -c: $0=sh, $1=disk, $2=xml, $3=sysReg, $4=swReg.
	cmd := exec.CommandContext(ctx, "pkexec", "sh", "-c", windowsOOBEMountScript, "sh", diskPath, xmlPath, sysRegPath, swRegPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("写入跳过 OOBE 配置超时")
		}
		return fmt.Errorf("写入跳过 OOBE 配置失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
