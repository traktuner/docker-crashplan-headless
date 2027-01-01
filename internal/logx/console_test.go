package logx

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestVendorConsoleIsPrivateAndRotatedWithoutParsingBodies(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "console")
	writer, err := OpenConsole(dir, 8, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("0123456789abcdefgh")); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	var joined []byte
	for _, name := range []string{"engine.log.2", "engine.log.1", "engine.log"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		joined = append(joined, raw...)
		info, _ := os.Stat(filepath.Join(dir, name))
		if info.Mode().Perm() != 0600 {
			t.Fatal("private native log exposed")
		}
	}
	if !bytes.Equal(joined, []byte("0123456789abcdefgh")) {
		t.Fatal("console bytes lost or parsed")
	}
}
func TestVendorConsoleRejectsSymlinkAndHardlinkedTargets(t *testing.T) {
	for _, link := range []bool{false, true} {
		dir := filepath.Join(t.TempDir(), "console")
		os.Mkdir(dir, 0700)
		outside := filepath.Join(t.TempDir(), "outside")
		os.WriteFile(outside, []byte("private-canary"), 0600)
		name := filepath.Join(dir, "engine.log")
		if link {
			os.Symlink(outside, name)
		} else {
			os.Link(outside, name)
		}
		if writer, err := OpenConsole(dir, 8, 2); err == nil {
			writer.Close()
			t.Fatal("unsafe native log opened")
		}
		raw, _ := os.ReadFile(outside)
		if string(raw) != "private-canary" {
			t.Fatal("unowned file changed")
		}
	}
}

func TestRotationDoesNotUnlinkAnUnsafeExistingBackup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "console")
	writer, err := OpenConsole(dir, 8, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	writer.Write([]byte("12345678"))
	outside := filepath.Join(t.TempDir(), "outside")
	os.WriteFile(outside, []byte("private-canary"), 0600)
	backup := filepath.Join(dir, "engine.log.2")
	os.Symlink(outside, backup)
	if _, err := writer.Write([]byte("9")); err == nil {
		t.Fatal("rotation accepted unowned link")
	}
	if _, err := os.Lstat(backup); err != nil {
		t.Fatal("rotation removed unsafe existing path")
	}
}

func TestRotatingLogKeepsEachRecordInOneFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "events")
	writer, err := OpenRotating(dir, "events.log", 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []string{"first\n", "second\n"} {
		if _, err := writer.Write([]byte(record)); err != nil {
			t.Fatal(err)
		}
	}
	writer.Close()
	for name, want := range map[string]string{"events.log.1": "first\n", "events.log": "second\n"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(raw) != want {
			t.Fatalf("%s: %q, %v", name, raw, err)
		}
	}
}

func TestRotatingLogRefusesAFifoWithoutBlocking(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "events")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "events.log"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := OpenRotating(dir, "events.log", 10, 2)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("fifo opened as log")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("open blocked on a fifo")
	}
}
