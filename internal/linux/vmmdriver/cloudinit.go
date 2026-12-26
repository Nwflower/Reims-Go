package vmmdriver

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ensureDefaultCloudInit generates a minimal NoCloud user-data/meta-data seed
// inside <vmDir>/cloud-init when the caller creates a networked VM with a
// writable disk and did not supply custom cloud-init files.
func (created *createdPaths) ensureDefaultCloudInit(vmDir, vmName, distroSlug, sshUser, explicitPubKey string) (*CloudInitConfig, string, error) {
	user := strings.TrimSpace(sshUser)
	if user == "" {
		user = defaultSSHUserForDistro(distroSlug)
	}
	pubKey, err := created.resolveOrGenerateSSHPublicKey(vmDir, explicitPubKey)
	if err != nil {
		return nil, user, err
	}

	ciDir := filepath.Join(vmDir, "cloud-init")
	if err := os.Mkdir(ciDir, 0o755); err != nil {
		return nil, user, fmt.Errorf("create cloud-init dir: %w", err)
	}
	created.add(ciDir)
	userDataPath := filepath.Join(ciDir, "user-data")
	metaDataPath := filepath.Join(ciDir, "meta-data")

	hostname := sanitizeHostname(vmName)
	userData := fmt.Sprintf(`#cloud-config
hostname: %s
manage_etc_hosts: true
ssh_pwauth: false
users:
  - name: %s
    sudo: ALL=(ALL) NOPASSWD:ALL
    groups: users, sudo
    shell: /bin/bash
    lock_passwd: true
    ssh_authorized_keys:
      - %s
`, hostname, user, pubKey)

	metaData := fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\n", hostname, hostname)

	if err := created.writeFile(userDataPath, []byte(userData), 0o644); err != nil {
		return nil, user, fmt.Errorf("write cloud-init user-data: %w", err)
	}
	if err := created.writeFile(metaDataPath, []byte(metaData), 0o644); err != nil {
		return nil, user, fmt.Errorf("write cloud-init meta-data: %w", err)
	}
	return &CloudInitConfig{
		UserData: userDataPath,
		MetaData: metaDataPath,
	}, user, nil
}

func defaultSSHUserForDistro(distroSlug string) string {
	switch strings.ToLower(strings.TrimSpace(distroSlug)) {
	case "ubuntu":
		return "ubuntu"
	case "debian":
		return "debian"
	case "fedora":
		return "fedora"
	case "alpine":
		return "alpine"
	default:
		return "linux"
	}
}

func sanitizeHostname(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "reims-linux"
	}
	if len(out) > 63 {
		out = strings.TrimRight(out[:63], "-")
	}
	return out
}

func (created *createdPaths) resolveOrGenerateSSHPublicKey(vmDir, explicit string) (string, error) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed, nil
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, candidate := range []string{"id_ed25519.pub", "id_rsa.pub", "id_ecdsa.pub"} {
			raw, err := os.ReadFile(filepath.Join(home, ".ssh", candidate))
			if err == nil {
				if line := firstNonEmptyLine(string(raw)); line != "" {
					return line, nil
				}
			}
		}
	}
	return created.generateVMSSHKeypair(vmDir)
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

func (created *createdPaths) generateVMSSHKeypair(vmDir string) (string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", fmt.Errorf("generate ed25519 key: %w", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return "", fmt.Errorf("marshal private key: %w", err)
	}
	privPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	if err := created.writeFile(filepath.Join(vmDir, "ssh_id_ed25519"), privPEM, 0o600); err != nil {
		return "", fmt.Errorf("write vm ssh private key: %w", err)
	}
	pubLine := formatOpenSSHEd25519PublicKey(pub, "reims-go")
	if err := created.writeFile(filepath.Join(vmDir, "ssh_id_ed25519.pub"), []byte(pubLine+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("write vm ssh public key: %w", err)
	}
	return pubLine, nil
}

// formatOpenSSHEd25519PublicKey encodes an Ed25519 public key into the standard
// OpenSSH authorized_keys wire format using only the Go standard library.
func formatOpenSSHEd25519PublicKey(pub ed25519.PublicKey, comment string) string {
	const keyType = "ssh-ed25519"
	buf := make([]byte, 0, 4+len(keyType)+4+len(pub))
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(keyType)))
	buf = append(buf, keyType...)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(pub)))
	buf = append(buf, pub...)
	encoded := base64.StdEncoding.EncodeToString(buf)
	if comment == "" {
		return keyType + " " + encoded
	}
	return keyType + " " + encoded + " " + comment
}
