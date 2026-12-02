package goldengate

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
)

type ImportOptions struct {
	Name           string `json:"name"`
	Dir            string `json:"dir"`
	DiskPath       string `json:"diskPath"`
	OpenCorePath   string `json:"openCorePath"`
	EFIDir         string `json:"efiDir"`
	CPUs           int    `json:"cpus"`
	Memory         string `json:"memory"`
	Resolution     string `json:"resolution"`
	GPU            string `json:"gpu"`
	InjectReimsGPU bool   `json:"injectReimsGPU"`
	SourceIPSW     string `json:"sourceIPSW"`
	DonorVM        string `json:"donorVM"`
	Start          bool   `json:"start"`
}

type BuildOptions struct {
	SSHUser              string `json:"sshUser,omitempty"`
	ReleaseManifestPath  string `json:"releaseManifestPath,omitempty"`
	ReleaseSignaturePath string `json:"releaseSignaturePath,omitempty"`
	AllowUnsignedRelease bool   `json:"allowUnsignedRelease,omitempty"`
	Name                 string `json:"name"`
	Dir                  string `json:"dir"`
	DonorVM              string `json:"donorVM"`
	IPSWPath             string `json:"ipswPath"`
	DownloadIPSW         bool   `json:"downloadIPSW"`
	KDKPath              string `json:"kdkPath"`
	DiskSize             string `json:"diskSize"`
	CPUs                 int    `json:"cpus"`
	Memory               string `json:"memory"`
	Resolution           string `json:"resolution"`
	GPU                  string `json:"gpu"`
	InjectReimsGPU       bool   `json:"injectReimsGPU"`
	WorkDir              string `json:"workDir"`
	Start                bool   `json:"start"`
}

type BuildStep string

const (
	StepDownload BuildStep = "download"
	StepPrepare  BuildStep = "prepare"
	StepAssemble BuildStep = "assemble"
	StepUpload   BuildStep = "upload"
	StepComplete BuildStep = "complete"
)

type ProgressEvent struct {
	Step    BuildStep `json:"step"`
	Percent int       `json:"percent"`
	Message string    `json:"message"`
}

type BuildResult struct {
	StartError   string `json:"startError,omitempty"`
	Name         string `json:"name"`
	Dir          string `json:"dir"`
	DiskPath     string `json:"diskPath"`
	OpenCorePath string `json:"openCorePath"`
	EFIPath      string `json:"efiPath"`
}

// CleanupStack rolls back resources registered by the current operation.
// Register a cleanup only after acquiring the resource.
type CleanupStack struct {
	actions []func() error
}

func (s *CleanupStack) Push(cleanup func() error) {
	s.actions = append(s.actions, cleanup)
}

func (s *CleanupStack) Commit() { s.actions = nil }

func (s *CleanupStack) Rollback() error {
	actions := s.actions
	s.actions = nil
	var failures []error
	for i := len(actions) - 1; i >= 0; i-- {
		if err := actions[i](); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

type HostPrereqs struct {
	RuntimeActive    bool
	DonorDir         string
	DonorStopped     bool
	InjectReimsGPU   bool
	PrebuiltKextsDir string
}

func CheckHostPrereqs(opts HostPrereqs) error {
	if !opts.RuntimeActive {
		return errors.New("an active Reims runtime is required")
	}
	if opts.DonorDir != "" {
		if _, err := requirePath(opts.DonorDir, true); err != nil {
			return fmt.Errorf("donor VM: %w", err)
		}
		if !opts.DonorStopped {
			return errors.New("the donor VM must be stopped")
		}
	}
	if opts.InjectReimsGPU {
		for _, name := range reimsKexts {
			if _, err := requirePath(filepath.Join(opts.PrebuiltKextsDir, name), true); err != nil {
				return err
			}
		}
	}
	return nil
}

var (
	vmNamePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	diskGiBPattern = regexp.MustCompile(`(?i)^(\d+)\s*G$`)
)

func ValidateImportOptions(opts ImportOptions) error {
	if !validVMName(opts.Name) {
		return fmt.Errorf("invalid VM name %q", opts.Name)
	}
	disk, err := requirePath(opts.DiskPath, false)
	if err != nil {
		return fmt.Errorf("import disk: %w", err)
	}
	if (opts.OpenCorePath == "") == (opts.EFIDir == "") {
		return errors.New("provide exactly one OpenCore image or EFI directory")
	}
	if opts.OpenCorePath != "" {
		for _, path := range []string{opts.OpenCorePath, filepath.Join(filepath.Dir(opts.OpenCorePath), "OVMF_CODE.fd"), filepath.Join(filepath.Dir(opts.OpenCorePath), "OVMF_VARS.fd")} {
			if _, err := requirePath(path, false); err != nil {
				return fmt.Errorf("OpenCore image: %w", err)
			}
		}
	} else if err := ValidateEFITree(opts.EFIDir); err != nil {
		return err
	}
	if opts.SourceIPSW != "" {
		if err := requireSupportedIPSW(opts.SourceIPSW); err != nil {
			return err
		}
	}
	return requireFreeSpace(opts.Dir, float64(disk.Size())/(1<<30))
}

func ValidateBuildOptions(opts BuildOptions) error {
	if !validVMName(opts.Name) {
		return fmt.Errorf("invalid VM name %q", opts.Name)
	}
	if !validVMName(opts.DonorVM) || strings.EqualFold(opts.Name, opts.DonorVM) {
		return fmt.Errorf("invalid donor VM name %q", opts.DonorVM)
	}
	if size := DiskSizeGiB(opts.DiskSize); size < MinTargetDiskGiB {
		return fmt.Errorf("target disk size must be at least %dG", MinTargetDiskGiB)
	}
	if opts.ReleaseManifestPath != "" && !opts.AllowUnsignedRelease && opts.ReleaseSignaturePath == "" {
		return errors.New("provide a release signature or explicitly allow an unsigned release manifest")
	}
	if (opts.IPSWPath != "") == opts.DownloadIPSW {
		return errors.New("provide a local IPSW or select IPSW download")
	}
	if opts.IPSWPath != "" {
		if err := requireSupportedIPSW(opts.IPSWPath); err != nil {
			return err
		}
	}
	if _, err := requirePath(opts.KDKPath, false); err != nil {
		return fmt.Errorf("provide a valid local %s KDK: %w", DefaultDonorBuild, err)
	}
	if err := requireFreeSpace(opts.Dir, MinBuildFreeGiB); err != nil {
		return err
	}
	if opts.WorkDir != "" {
		return requireFreeSpace(opts.WorkDir, MinBuildFreeGiB)
	}
	return nil
}

func validVMName(name string) bool {
	return vmNamePattern.MatchString(name) && filepath.IsLocal(name) && !strings.HasSuffix(name, ".")
}

// DiskSizeGiB parses a disk size in GiB and returns zero for invalid sizes.
func DiskSizeGiB(size string) int64 {
	match := diskGiBPattern.FindStringSubmatch(strings.TrimSpace(size))
	if match == nil {
		return 0
	}
	// Bound the size to a signed byte count before passing it to qemu-img.
	gib, err := strconv.ParseUint(match[1], 10, 33)
	if err != nil {
		return 0
	}
	return int64(gib)
}

func requireSupportedIPSW(path string) error {
	info, err := InspectIPSW(path)
	if err != nil {
		return err
	}
	if !info.Supported {
		return errors.New(info.Reason)
	}
	return nil
}

func requirePath(path string, directory bool) (os.FileInfo, error) {
	stat, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if directory && !stat.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", path)
	}
	if !directory && !stat.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return stat, nil
}

func requireFreeSpace(path string, gib float64) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("destination directory is required")
	}
	dir, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	for {
		_, err := requirePath(dir, true)
		if err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if !errors.Is(err, os.ErrNotExist) || parent == dir {
			return err
		}
		dir = parent
	}
	free, ok := host.FreeGB(dir)
	if !ok {
		return fmt.Errorf("cannot read free space at %s", dir)
	}
	if free < gib {
		return fmt.Errorf("insufficient disk space at %s: %.1f GiB free, %.1f GiB needed", dir, free, gib)
	}
	return nil
}

// BuildGuestAssemblyScript expects the target's guest disk identifier and a guest
// work directory as arguments. The bridge serves the pinned inputs and any
// supplied upstream release manifest.
func BuildGuestAssemblyScript(guestBridgeURL, token string, opts BuildOptions, releaseAssets ...string) string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	manifest := DefaultManifest()
	digests := make(map[string]string)
	for _, assets := range [][]UpstreamAsset{manifest.Assets, manifest.SystemAssets} {
		for _, asset := range assets {
			digests[asset.ID] = asset.SHA256
		}
	}
	var script strings.Builder
	script.WriteString("#!/bin/bash\nset -euo pipefail\nexport PYTHONDONTWRITEBYTECODE=1\n")
	fmt.Fprintf(&script, "bridge=%s\nauth=%s\ndonor_build=%s\npatcher_commit=%s\ntarget_gib=%d\n",
		quote(strings.TrimRight(guestBridgeURL, "/")), quote("Authorization: Bearer "+token),
		quote(DefaultDonorBuild), quote(haoPatcherCommit), DiskSizeGiB(opts.DiskSize))
	fmt.Fprintf(&script, "patcher_hash=%s\nipsw_hash=%s\nruntime_hash=%s\nkdk_hash=%s\nrestore_hash=%s\nmin_free_kib=%d\n",
		digests["hao-patcher"], digests["ipsw"], digests["hao-runtime"], digests["kdk"], digests["restore-ipsw"], MinBuildFreeGiB<<20)
	script.WriteString(`
die() { printf '%s\n' "$*" >&2; exit 1; }
[[ $# == 2 ]] || die "usage: assemble.sh diskN guest-work-directory"
[[ $1 =~ ^disk[0-9]+$ ]] || die "expected an attached whole disk identifier"
target=$1
[[ $(uname -m) == x86_64 && $(sw_vers -buildVersion) == "$donor_build" ]] ||
    die "expected an Intel macOS $donor_build donor"
free_kib=$(df -Pk "$2" | awk 'NR == 2 {print $4}')
[[ $free_kib =~ ^[0-9]+$ ]] && (( free_kib >= min_free_kib )) ||
    die "the donor work volume needs at least $((min_free_kib >> 20)) GiB of free space"
python=$(command -v python3.14) || die "python3.14 is required on the donor"
sudo -n true

disk_bytes=$(diskutil info -plist "$target" | plutil -extract TotalSize raw -o - -)
(( disk_bytes >= target_gib * 1073741824 )) || die "target disk is smaller than $target_gib GiB"
work=$(mktemp -d "$(cd "$2" && pwd -P)/goldengate.XXXXXXXX")
cleanup() {
    status=$?
    trap - EXIT
    cd /
    if ! sudo -n rm -rf -- "$work"; then
        printf 'could not remove guest work directory %s\n' "$work" >&2
        if [[ $status == 0 ]]; then status=1; fi
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export TMPDIR="$work/tmp"
cache="$work/cache"
mkdir -p "$TMPDIR" "$cache/sha256" "$work/patcher" "$work/bin"
ln -s "$python" "$work/bin/python3"
export PATH="$work/bin:$PATH"
progress() {
    printf '{"step":"%s","percent":%s,"message":"%s"}\n' "$1" "$2" "$3" |
        curl -fsS -H "$auth" -H 'Content-Type: application/json' --data-binary @- "$bridge/progress"
}
fetch() {
    curl -fsS -H "$auth" -o "$2" "$bridge/files/$1"
}
fetch_checked() {
    fetch "$1" "$2"
    printf '%s  %s\n' "$3" "$2" | shasum -a 256 -c -
}

progress download 5 'Downloading assembly inputs'
fetch_checked hao-patcher "$work/patcher.tar.gz" "$patcher_hash"
tar -xzf "$work/patcher.tar.gz" --strip-components 1 -C "$work/patcher"
cd "$work/patcher"
[[ $(cat pipeline/SOURCE_COMMIT) == "$patcher_commit" ]] || die "unexpected hao-patcher commit"
printf '{"commit":"%s"}\n' "$patcher_commit" > .hao-source
release="$work/release.json"
fetch_checked hao-runtime "$cache/sha256/$runtime_hash" "$runtime_hash"
fetch_checked ipsw "$cache/sha256/$ipsw_hash" "$ipsw_hash"
fetch_checked kdk "$cache/sha256/$kdk_hash" "$kdk_hash"
restore=store/inputs/ipsw-27.2.1-26B131/UniversalMac_27.2.1_26B131_Restore.ipsw
mkdir -p "$(dirname "$restore")"
mkdir -p store
`)
	if opts.ReleaseManifestPath != "" {
		fmt.Fprintf(&script, "export HAO_MIRROR=%s\n", quote(strings.TrimRight(guestBridgeURL, "/")+"/"+token))
		script.WriteString(`
fetch hao-release "$release"
"$python" -I -B -c 'import json,sys; r=json.load(open(sys.argv[1])); sys.exit(0 if r["assembly"]=="generic-26B131" and r["hao_patcher"]==sys.argv[2] else "release does not match generic-26B131 or the pinned patcher commit")' "$release" "$patcher_commit"
assets_dir="$work/release-assets"
mkdir -p "$assets_dir"
`)
		for _, name := range releaseAssets {
			fmt.Fprintf(&script, "fetch %s \"$assets_dir/\"%s\n", quote(url.PathEscape(ReleaseAssetKeyPrefix+name)), quote(name))
		}
		script.WriteString(`"$python" -I -B - "$release" "$assets_dir" "$cache" <<'PY'
import hashlib
import json
import os
import sys
from pathlib import Path

release, assets, cache = map(Path, sys.argv[1:])
for row in json.loads(release.read_text()).get("downloads") or []:
    if row.get("row") != "psp_2.0.5":
        continue
    asset = assets / Path(row["name"]).name
    if not asset.is_file():
        sys.exit(f"provide a local PatcherSupportPkg 2.0.5 file named {asset.name} beside the release manifest")
    with asset.open("rb") as src:
        digest = hashlib.file_digest(src, "sha256").hexdigest()
    if digest != row["sha256"] or asset.stat().st_size != row["size"]:
        sys.exit(f"local PatcherSupportPkg 2.0.5 does not match the release manifest: {asset.name}")
    os.link(asset, cache / "sha256" / digest)
PY
`)
		if opts.AllowUnsignedRelease {
			script.WriteString(`"$python" -I -B tools/acquire/acquire fetch "$release" --cache "$cache" --assets-from "$assets_dir"
`)
		} else {
			script.WriteString(`fetch hao-release-signature "$release.sig"
"$python" -I -B tools/hao/hao fetch "$release" --cache "$cache" --assets-from "$assets_dir"
`)
		}
		script.WriteString(`"$python" -I -B pipeline/place "$release" "$cache"
if ! "$python" -I -B -c 'import json,sys; r=json.load(open(sys.argv[1])); sys.exit(not any(d["row"]=="ipsw_27_0" and d.get("stream") and d.get("pins") and d["sha256"]==sys.argv[2] for d in r.get("downloads", [])))' "$release" "$restore_hash"; then
    fetch_checked restore-ipsw "$restore" "$restore_hash"
fi
`)
	} else {
		for _, id := range []string{"opencore", "lilu", "cryptexfixup", "virtualsmc", "hfsplus", "tahoe-installer"} {
			fmt.Fprintf(&script, "fetch_checked %s \"$cache/sha256/%s\" %s\n", id, digests[id], digests[id])
		}
		script.WriteString(guestSourceInputs)
	}
	script.WriteString(`
progress prepare 25 'Preparing Golden Gate and Tahoe inputs'
"$python" -I -B pipeline/make-on-mac "$release" --cache "$cache" --work "$work/prepare"

fl_row=pipeline/inputs/common/fl
fl=$(awk '!/^#/ && NF == 2 {print $2}' "$fl_row")
fl_status=0
if [[ -x $fl ]]; then "$fl" || fl_status=$?; fi
if [[ $fl_status != 2 ]]; then
    fl_source=pipeline/unpack/pristine-tools
    fl=store/artifacts/fl-tahoe/fl
    mkdir -p "$(dirname "$fl")"
    cc -O2 -arch x86_64 -mmacosx-version-min=26.0 -o "$fl" "$fl_source/fl.c"
    codesign -s - -f --entitlements "$fl_source/ent.plist" "$fl"
    fl_status=0
    "$fl" || fl_status=$?
    if [[ $fl_status == 137 ]]; then
        die "fl was killed by AMFI. The donor VM requires SIP filesystem protection disabled (csr-active-config=03080000) and amfi_get_out_of_my_way=1."
    fi
    [[ $fl_status == 2 ]] || die "the newly signed fl returned $fl_status (expected 2)"
    shasum -a 256 "$fl" > "$fl_row"
fi
"$python" -I -B pipeline/golden-run pipeline/assemblies/generic-26B131.json \
    --stage-kit --link-on-target --no-cryptex-cache --work "$work/stage" --record "$work/record"

progress assemble 55 'Assembling the attached target disk'
kit="$work/stage/share"
local_disk_work="$work/assembly"
sudo -n /usr/bin/env PYTHONDONTWRITEBYTECODE=1 /bin/sh "$kit/assembly-source/golden-assemble.sh" "$kit" "$local_disk_work" \
    --disk "$target" --confirm-disk "$target" --no-cryptex-cache

progress upload 90 'Uploading the boot EFI'
oc="$local_disk_work/work/boot-efi/payload/EFI/OC"
if [[ -f /usr/standalone/i386/apfs.efi ]] && sudo -n test ! -f "$oc/Drivers/apfs.efi"; then
    sudo -n mkdir -p "$oc/Drivers"
    sudo -n cp /usr/standalone/i386/apfs.efi "$oc/Drivers/apfs.efi"
fi
if sudo -n test -f "$oc/Drivers/apfs.efi"; then
    sudo -n "$python" -I -B - "$oc/config.plist" <<'PY'
import plistlib
import sys
from pathlib import Path

path = Path(sys.argv[1])
config = plistlib.loads(path.read_bytes())
uefi = config["UEFI"]
drivers = uefi["Drivers"]
for driver in drivers:
    if driver.get("Path", "").lower() == "apfs.efi":
        driver["Enabled"] = True
        break
else:
    drivers.append(dict(Path="apfs.efi", Enabled=True, LoadEarly=False,
                        Arguments="", Comment="APFS driver"))
uefi["APFS"]["GlobalConnect"] = True
path.write_bytes(plistlib.dumps(config, sort_keys=False))
PY
fi
sudo -n tar -czf - -C "$local_disk_work/work/boot-efi/payload" EFI > "$work/EFI.tar.gz"
curl -fsS -H "$auth" -H 'Content-Type: application/gzip' \
    --data-binary @"$work/EFI.tar.gz" "$bridge/upload-efi"
progress complete 100 'Assembly complete'
`)
	return script.String()
}

const ReleaseAssetKeyPrefix = "release-asset-"
const PatcherSupportPkgFilename = "Universal-Binaries.dmg"

const guestSourceInputs = `
for input in kernel_repair_efi.tar kernel_repair_binding.tar intel_commpage_abi.hpp; do
    fetch "$input" "$work/$input" ||
        die "the pinned kernel repair input $input is missing from the host Golden Gate cache (source-inputs/)"
done
fetch psp_2.0.5 "$work/` + PatcherSupportPkgFilename + `" ||
    die "provide a local PatcherSupportPkg 2.0.5 ` + PatcherSupportPkgFilename + ` in the host Golden Gate cache (source-inputs/)"
fetch_checked restore-ipsw "$restore" "$restore_hash"
"$python" -I -B - "$work" "$cache" "$release" <<'PY'
import json
import os
import runpy
import shutil
import subprocess
import sys
import tarfile
from pathlib import Path

work, cache, release = (Path(arg) for arg in sys.argv[1:])
locks = [Path("pipeline/inputs") / name for name in ("golden/26B131", "25G342", "common")]
lock = runpy.run_path("pipeline/lock.py")
classes = json.loads(Path("pipeline/release-classes.json").read_text())["rows"]

def location(row):
    folder = next(p for p in locks if (p / row).is_file())
    digest, path = lock["rows"](str(folder))[row]
    return str(folder), digest, Path(path)

def check(row):
    folder, _, _ = location(row)
    lock["path"](folder, row)

for row in ("kernel_repair_efi", "kernel_repair_binding", "intel_commpage_abi"):
    _, _, dest = location(row)
    if row == "intel_commpage_abi":
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(work / "intel_commpage_abi.hpp", dest)
    else:
        dest.mkdir(parents=True)
        with tarfile.open(work / (row + ".tar")) as archive:
            archive.extractall(dest, filter="data")
    check(row)

_, _, psp = location("psp_2.0.5")
psp.parent.mkdir(parents=True, exist_ok=True)
os.link(work / "` + PatcherSupportPkgFilename + `", psp)
check("psp_2.0.5")

for row in ("installer", "kdk", "ipsw_tool", "opencore_release", "virtualsmc_release",
            "ocbinarydata_hfsplus", "python_arm64", "python_x86_64",
            *(name for name, entry in classes.items()
              if name.startswith("python_site_") and entry["class"] == "download")):
    _, digest, dest = location(row)
    src = cache / "sha256" / digest
    dest.parent.mkdir(parents=True, exist_ok=True)
    if src.exists():
        os.link(src, dest)
    else:
        subprocess.run(["curl", "-fsSL", "-o", str(dest), classes[row]["url"]], check=True)
    check(row)

runtime = classes["hao_runtime"]
_, _, payload = location("hao_runtime")
unpack = runpy.run_path("pipeline/place")["unpack_archive"]
unpack(cache / "sha256" / runtime["source_sha256"], payload, runtime["unpack"])

def build(row, producer=Path("tools/asset-build/asset-build"), args=()):
    _, _, dest = location(row)
    out = work / row
    subprocess.run([sys.executable, "-I", "-B", str(producer.resolve()), row, str(out), *args], check=True)
    dest.parent.mkdir(parents=True, exist_ok=True)
    shutil.move(out / dest.name if (out / dest.name).is_file() else out, dest)
    check(row)

for row in ("oclp_source", "ripatch", "display_state_shim", "corewifi_compat",
            "windowserver_filter_shim", "corespotlight_compat_shim"):
    build(row)
_, _, ripatch = location("ripatch")
ripatch.chmod(0o755)

def checkout(name, revision):
    dest = work / name
    subprocess.run(["git", "init", "-q", str(dest)], check=True)
    git = ["git", "-C", str(dest)]
    subprocess.run([*git, "fetch", "--depth=1", "https://github.com/lythka/" + name, revision], check=True)
    subprocess.run([*git, "checkout", "-q", "--detach", "FETCH_HEAD"], check=True)
    return dest

patcher_checkout = checkout("hao-patcher", Path("pipeline/SOURCE_COMMIT").read_text().strip())
producer = patcher_checkout / "tools/asset-build/asset-build"
runtime_revision = runpy.run_path(str(producer))["HAO_RUNTIME_CODEID"]
runtime_checkout = checkout("hao-runtime", runtime_revision)
build("codeid_carrier", producer, ("--hao-runtime", str(runtime_checkout)))

made = ["golden_gate_userspace", "darwin27_kernel", "python_site", "qemu_reference_efi",
        "tahoe_kmutil", "tahoe_basesystem", "tahoe_os_cache_x86_64h", "tahoe_native_donors",
        "tahoe_extensions_donors", "tahoe_driverkit_donors", "tahoe_boot_donors",
        "tahoe_recovery_donors", "tahoe_kc_builder", "hao_runtime"]
release.write_text(json.dumps({
    "assembly": "generic-26B131",
    "assets": [{"row": "hao_runtime", "sha256": runtime["source_sha256"]}],
    "made_on_mac": [{"row": row} for row in made],
}))
PY
`
