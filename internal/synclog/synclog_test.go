package synclog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	valid    = "[12.30.26 02:53:48.001 INFO  x BackupClientV1] SYNC:: Manifest validation failed. txValid=false, replace=true"
	told     = "[12.30.26 02:53:48.002 WARN  x BackupClientV1] SYNC:: Remote server told us to replace our local manifest files!!"
	replaced = "[12.30.26 10:28:05.000 INFO  x SourceSyncHandler] BackupFileHistoriesMessage: After replace of FMF."
	noisy    = "[12.30.26 10:35:31.000 INFO  x SourceSyncHandler] SYNC:: BlockManifestDataMessage: Accepting block manifest - done=false"
	other    = "[12.30.26 10:35:32.000 INFO  x Other] nothing to see"
)

func write(t *testing.T, path string, mode int, lines ...string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|mode, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(strings.Join(lines, "")); err != nil {
		t.Fatal(err)
	}
}

func expect(t *testing.T, got *bytes.Buffer, lines ...string) {
	t.Helper()
	want := ""
	for _, line := range lines {
		want += line + "\n"
	}
	if got.String() != want {
		t.Fatalf("kept lines:\n%s\nwant:\n%s", got.String(), want)
	}
}

func TestCatchUpKeepsTriggersOldestFirstAndDropsProgress(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "service.log.2"), 0, valid+"\n", other+"\n")
	write(t, filepath.Join(dir, "service.log.1"), 0, told+"\n", noisy+"\n")
	write(t, filepath.Join(dir, "service.log.0"), 0, other+"\n", replaced+"\n")
	var out bytes.Buffer
	follower := New(dir, &out, nil)
	defer follower.close()
	follower.catchUp()
	expect(t, &out, valid, told, replaced)
}

func TestFollowsTheEngineAcrossRolloverAndHalfWrittenLines(t *testing.T) {
	dir := t.TempDir()
	current := filepath.Join(dir, "service.log.0")
	var out bytes.Buffer
	follower := New(dir, &out, nil)
	defer follower.close()
	follower.catchUp() // no engine log yet

	write(t, current, os.O_APPEND, valid+"\n", told[:40])
	follower.poll()
	expect(t, &out, valid)

	write(t, current, os.O_APPEND, told[40:]+"\n")
	follower.poll()
	// Written before the rename, read after it.
	write(t, current, os.O_APPEND, replaced+"\n")
	if err := os.Rename(current, filepath.Join(dir, "service.log.1")); err != nil {
		t.Fatal(err)
	}
	follower.poll() // the new file does not exist yet
	write(t, current, os.O_APPEND, valid+"\n")
	follower.poll()
	expect(t, &out, valid, told, replaced, valid)

	write(t, current, os.O_TRUNC, "SYNC:: short\n")
	follower.poll()
	expect(t, &out, valid, told, replaced, valid, "SYNC:: short")
}

func TestRestartDoesNotRepeatKeptLines(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "service.log.0"), 0, valid+"\n", told+"\n")
	kept := filepath.Join(dir, "sync-events.log")
	write(t, kept, 0, valid+"\n")
	var out bytes.Buffer
	follower := New(dir, &out, []string{kept, filepath.Join(dir, "sync-events.log.1")})
	defer follower.close()
	follower.catchUp()
	expect(t, &out, told)
}

func TestOverlongLineIsCutAndTheNextLineSurvives(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "service.log.0"), 0, valid+strings.Repeat("x", 3*maxLine)+"\n", told+"\n")
	var out bytes.Buffer
	follower := New(dir, &out, nil)
	defer follower.close()
	follower.catchUp()
	lines := strings.Split(out.String(), "\n")
	if len(lines) != 3 || len(lines[0]) != maxLine || lines[1] != told {
		t.Fatalf("unexpected lines: %d, first %d bytes", len(lines), len(lines[0]))
	}
}

func TestDoesNotReadThroughASymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	write(t, outside, 0, valid+"\n")
	if err := os.Symlink(outside, filepath.Join(dir, "service.log.0")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	follower := New(dir, &out, nil)
	defer follower.close()
	follower.catchUp()
	expect(t, &out)
}

func TestRunReadsTheLastLinesWhenStopped(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	started := make(chan struct{})
	follower := New(dir, &out, nil)
	follower.caughtUp = func() { close(started) }
	go func() { defer close(done); follower.Run(ctx, time.Hour) }()
	<-started
	write(t, filepath.Join(dir, "service.log.0"), 0, valid+"\n")
	cancel()
	<-done
	expect(t, &out, valid)
}
