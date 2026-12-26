package stambhadriver

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSerialCursor(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "serial.log")
	var cursor serialCursor
	previous := "STELA FATAL stale\n"
	if err := os.WriteFile(path, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	start := int64(len(previous))
	check := func(log string) {
		t.Helper()
		want, err := ParseInstallSerial(strings.NewReader(log), true, false, InstallStageRestoring)
		if err != nil {
			t.Fatal(err)
		}
		got, err := cursor.read(dir, start, "boot", InstallStageRestoring, false)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("progress = %+v, %v, want %+v", got, err, want)
		}
	}
	var log string
	for _, part := range []string{
		"restore-step-user-progress = 2",
		"3\r\nINSTALL STAGE step=restore_system_image elapsed=1 s image=5/10 MiB (50%)\n",
		"restore-step-user-progress = 1\nAMRError: 10", "0\n",
		"Transfer: incomplete - received\nfailed to install splat\nINSTALL REFUSED\n",
	} {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(part)
		if closeErr := f.Close(); closeErr != nil || err != nil {
			t.Fatalf("append: %v, close: %v", err, closeErr)
		}
		log += part
		check(log)
		check(log)
		if want := start + int64(strings.LastIndex(log, "\n")+1); cursor.offset != want {
			t.Fatalf("offset = %d, want %d", cursor.offset, want)
		}
	}
	log = "restore-step-user-progress = 7\n"
	if err := os.WriteFile(path, []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	check(log)
	if cursor.offset != int64(len(log)) {
		t.Fatal("cursor did not reset after truncation")
	}
	log = "restore-step-user-progress = 3\nnew attempt\n"
	if err := os.WriteFile(path, []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	check(log)
	start = int64(len(log))
	check("")
}

func TestRestorePhaseSpelling(t *testing.T) {
	for step, want := range map[string]string{
		"  SET BOOTABLE  ":             "sealing",
		"create protected_filesystems": "boot_policy",
		"restore system image":         "writing_image",
		"create filesystem partitions": "formatting",
		"unrecognized":                 "booting",
	} {
		if got := classifyRestorePhase(step); got != want {
			t.Errorf("%s: %s, want %s", step, got, want)
		}
	}
}
