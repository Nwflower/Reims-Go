package vmmdriver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureDefaultCloudInitExplicitKey(t *testing.T) {
	vmDir := t.TempDir()
	pub := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKeyForCloudInit test@host"

	var created createdPaths
	ci, user, err := created.ensureDefaultCloudInit(vmDir, "Ubuntu_Dev.01", "ubuntu", "", pub)
	if err != nil {
		t.Fatalf("ensureDefaultCloudInit: %v", err)
	}
	if user != "ubuntu" {
		t.Fatalf("user = %q, want ubuntu", user)
	}
	rawUD, err := os.ReadFile(ci.UserData)
	if err != nil {
		t.Fatalf("read user-data: %v", err)
	}
	ud := string(rawUD)
	if !strings.HasPrefix(ud, "#cloud-config\n") || !strings.Contains(ud, "name: ubuntu") || !strings.Contains(ud, pub) {
		t.Fatalf("unexpected user-data:\n%s", ud)
	}
	rawMD, err := os.ReadFile(ci.MetaData)
	if err != nil {
		t.Fatalf("read meta-data: %v", err)
	}
	if !strings.Contains(string(rawMD), "local-hostname: ubuntu-dev-01") {
		t.Fatalf("unexpected meta-data:\n%s", string(rawMD))
	}
}

func TestGenerateVMSSHKeypair(t *testing.T) {
	vmDir := t.TempDir()
	var created createdPaths
	pubLine, err := created.generateVMSSHKeypair(vmDir)
	if err != nil {
		t.Fatalf("generateVMSSHKeypair: %v", err)
	}
	if !strings.HasPrefix(pubLine, "ssh-ed25519 ") || !strings.HasSuffix(pubLine, " reims-go") {
		t.Fatalf("unexpected OpenSSH pubkey format: %q", pubLine)
	}
	if _, err := os.Stat(filepath.Join(vmDir, "ssh_id_ed25519")); err != nil {
		t.Fatalf("private key missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vmDir, "ssh_id_ed25519.pub")); err != nil {
		t.Fatalf("public key missing: %v", err)
	}
}
