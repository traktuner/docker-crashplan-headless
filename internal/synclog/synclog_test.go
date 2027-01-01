package synclog

import (
	"bytes"
	"context"
	"io"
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
	// Every sync handler line starts with "SYNC::<ids>:", also the per-message ones.
	noisy = "[12.30.26 10:35:31.000 INFO  x SourceSyncHandler] SYNC::BT-1>2: BlockManifestDataMessage: Accepting block manifest - done=false"
	batch = "[12.30.26 10:35:31.500 INFO  x TargetSyncHandler] SYNC::BS-2>1: Sending batch of blocks - read(ms)=1"
	other = "[12.30.26 10:35:32.000 INFO  x Other] nothing to see"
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
	write(t, filepath.Join(dir, "service.log.1"), 0, told+"\n", noisy+"\n", batch+"\n")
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

func TestKeepsEveryWayTheEngineResetsItsTransactionLog(t *testing.T) {
	triggers := []string{
		"SYNC::BT-1>2: FMF repair is needed. Clearing Tx and resetting resume point. x",
		"SYNC::BT-1>2: BlockManifestDataMessage: BlockManifestRuntimeException receiving block manifest data! TxLog cleared",
		"MM BT-1>2: CLEARING MANIFEST",
		"BC BT-1>2: Sending CLEAR MANIFEST!!!",
		"BC BT-1>2: REPLACE MANIFEST CALLED!",
		"SYNC::BT-1>2: TX-CLIENT: NO MATCH; CLEARING TX.",
		"SYNC::BS-2>1: TX-SERVER: NO MATCH; marking as validated",
		"SYNC::BT-1>2: Caught ClearTxLogException exception!, Clearing TX Log",
		"x - Clearing TXLog to trigger sync.",
		"SYNC::BS-2>1: Force replace manifest.",
		"COMPACT:: foundDups=false, setting replaceManifest, archiveGuid=1",
		"Setting REPLACE MANIFEST INDICATOR to true, /x",
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "service.log.0"), 0, strings.Join(triggers, "\n")+"\n")
	var out bytes.Buffer
	follower := New(dir, &out, nil)
	defer follower.close()
	follower.catchUp()
	expect(t, &out, triggers...)
}

// rotate does what the vendor's log4j does with two rolled files.
func rotate(t *testing.T, dir string) {
	t.Helper()
	name := func(i string) string { return filepath.Join(dir, "service.log."+i) }
	_ = os.Rename(name("1"), name("2"))
	if err := os.Rename(name("0"), name("1")); err != nil {
		t.Fatal(err)
	}
}

func TestTwoRolloversBetweenPollsLoseNothing(t *testing.T) {
	dir := t.TempDir()
	current := filepath.Join(dir, "service.log.0")
	write(t, current, 0, valid+"\n")
	var out bytes.Buffer
	follower := New(dir, &out, nil)
	defer follower.close()
	follower.catchUp()
	rotate(t, dir)
	write(t, current, os.O_APPEND, told+"\n")
	rotate(t, dir)
	write(t, current, os.O_APPEND, replaced+"\n")
	follower.poll()
	follower.poll()
	expect(t, &out, valid, told, replaced)
}

type rolloverOnFirstWrite struct {
	bytes.Buffer
	then func()
}

func (w *rolloverOnFirstWrite) Write(p []byte) (int, error) {
	if w.then != nil {
		w.then()
		w.then = nil
	}
	return w.Buffer.Write(p)
}

func TestRolloverDuringCatchUpLosesNothing(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "service.log.2"), 0, valid+"\n")
	write(t, filepath.Join(dir, "service.log.1"), 0, told+"\n")
	write(t, filepath.Join(dir, "service.log.0"), 0, replaced+"\n")
	out := &rolloverOnFirstWrite{}
	out.then = func() {
		rotate(t, dir)
		write(t, filepath.Join(dir, "service.log.0"), 0, "SYNC:: new\n")
	}
	follower := New(dir, out, nil)
	defer follower.close()
	follower.catchUp()
	follower.poll()
	expect(t, &out.Buffer, valid, told, replaced, "SYNC:: new")
}

type stalled struct{ release chan struct{} }

func (s stalled) Write(p []byte) (int, error) { <-s.release; return len(p), nil }
func (s stalled) Close() error                { <-s.release; return nil }

func TestStopDoesNotWaitForAStalledDisk(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "service.log.0"), 0, valid+"\n")
	out := stalled{release: make(chan struct{})}
	defer close(out.release)
	open := func() (io.WriteCloser, []string, error) { return out, nil, nil }
	returnsSoon(t, start(dir, open, time.Hour, 20*time.Millisecond))
}

func returnsSoon(t *testing.T, call func()) {
	t.Helper()
	returned := make(chan struct{})
	go func() { call(); close(returned) }()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on the sync log")
	}
}

func TestNeitherStartNorStopWaitForASlowOpen(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var stop func()
	returnsSoon(t, func() {
		stop = start(t.TempDir(), func() (io.WriteCloser, []string, error) {
			<-release
			return nil, nil, io.ErrClosedPipe
		}, time.Hour, 20*time.Millisecond)
	})
	returnsSoon(t, stop)
}

func TestRolloversBeforeTheFirstReadLoseNothing(t *testing.T) {
	dir := t.TempDir()
	current := filepath.Join(dir, "service.log.0")
	var out bytes.Buffer
	follower := New(dir, &out, nil)
	defer follower.close()
	follower.catchUp() // the engine has not written yet
	write(t, current, os.O_APPEND, valid+"\n")
	rotate(t, dir)
	write(t, current, os.O_APPEND, told+"\n")
	rotate(t, dir)
	write(t, current, os.O_APPEND, replaced+"\n")
	follower.poll()
	expect(t, &out, valid, told, replaced)
}

func TestACutOffSavedLineDoesNotSwallowTheNext(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "service.log.0"), 0, valid+"\n", told+"\n")
	kept := filepath.Join(dir, "sync-events.log")
	write(t, kept, 0, valid+"\n", told[:30])
	want := valid + "\n" + told[:30] + "\n" + told + "\n"
	for restart := 0; restart < 2; restart++ {
		out, err := os.OpenFile(kept, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		follower := New(dir, out, []string{kept})
		follower.catchUp()
		follower.close()
		out.Close()
		if got, _ := os.ReadFile(kept); string(got) != want {
			t.Fatalf("restart %d saved:\n%s", restart, got)
		}
	}
}

func TestReadsNoMoreOfASavedFileThanItCanHaveWritten(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "service.log.0"), 0, told+"\n")
	kept := filepath.Join(dir, "sync-events.log")
	write(t, kept, 0, strings.Repeat("filler\n", keptLimit/7+1), told+"\n")
	var out bytes.Buffer
	follower := New(dir, &out, []string{kept})
	defer follower.close()
	follower.catchUp()
	expect(t, &out, told)
}
