// Package synclog keeps the engine log lines that say why a manifest sync or
// replace started. service.log rolls over within days while such a sync runs,
// so by the time anyone looks, the line that started it is usually gone.
package synclog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

const (
	engineLog = "service.log."
	maxLine   = 16 << 10
	// The vendor default keeps two rolled files; a raised count is read too.
	maxRolled = 20
	// More than one saved file can hold, whatever a file on disk claims.
	keptLimit = 4 << 20
)

// markers are the engine's own texts for the ways into and out of a sync.
// The sync handlers start every line with "SYNC::<ids>:", also the ones per
// message, so only exact texts are listed. "SYNC:: " with the space starts the
// validation results and replace decisions.
var markers = split(
	"SYNC:: ",
	"REPLACE MANIFEST",
	// Why the target side asks for a replace.
	"Force replace manifest",
	"setting replaceManifest",
	"RESUMING replace manifest",
	"Resume point found but INCORRECT",
	"RESUME Replacing source bmf",
	"REPLACING source bmf",
	"Truncating source bmf",
	"Clearing source bmf",
	"After replace of",
	// What empties the transaction log or a manifest, which leads to a replace.
	"TX-CLIENT: NO MATCH",
	"TX-SERVER: NO MATCH",
	"ClearTxLog",
	"CLEARING MANIFEST",
	"CLEAR MANIFEST",
	"BlockManifestRuntimeException",
	"FMF repair is needed",
	"Last FileId match FAILED",
	"File verification FAILED",
	"Clearing TXLog to trigger sync",
	"Unknown TX. Clearing",
	"File mod does not match",
	// Engine starts and stops, to tell them apart from the rest.
	"STARTED CrashPlan",
	"ShutdownHook",
	"SHUTDOWN::",
)

func split(texts ...string) [][]byte {
	out := make([][]byte, len(texts))
	for i, text := range texts {
		out[i] = []byte(text)
	}
	return out
}

func relevant(line []byte) bool {
	for _, marker := range markers {
		if bytes.Contains(line, marker) {
			return true
		}
	}
	return false
}

// Follower copies the relevant lines of <logDir>/service.log.* to out.
type Follower struct {
	dir  string
	out  io.Writer
	kept []string
	// seen holds digests of the saved lines, only during the first pass. It is
	// bounded by the size of the output files.
	seen     map[[sha256.Size]byte]bool
	file     *os.File
	offset   int64
	partial  []byte
	caughtUp func()
}

// New follows the engine logs in logDir. kept names the earlier output files,
// so that a restart does not save their lines again.
func New(logDir string, out io.Writer, kept []string) *Follower {
	return &Follower{dir: logDir, out: out, kept: kept}
}

// Start opens the output and follows the engine logs, both in the background:
// a stalled disk must hold up neither the start nor the exit of the service.
// The returned stop waits a short time for the last lines.
func Start(logDir string, open func() (out io.WriteCloser, kept []string, err error)) (stop func()) {
	return start(logDir, open, 5*time.Second, 5*time.Second)
}

func start(logDir string, open func() (io.WriteCloser, []string, error), every, wait time.Duration) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, kept, err := open()
		if err != nil {
			return // open reports it
		}
		defer out.Close()
		New(logDir, out, kept).Run(ctx, every)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(wait):
		}
	}
}

// Run reads until ctx ends, then once more for the engine's last lines.
func (f *Follower) Run(ctx context.Context, every time.Duration) {
	defer f.close()
	f.catchUp()
	if f.caughtUp != nil {
		f.caughtUp()
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			f.poll()
			return
		case <-ticker.C:
			f.poll()
		}
	}
}

// catchUp reads what the engine logs still hold, oldest first.
func (f *Follower) catchUp() {
	f.seen = map[[sha256.Size]byte]bool{}
	defer func() { f.seen = nil }()
	f.endCutOffLine()
	for _, path := range f.kept {
		if file := openLog(path); file != nil {
			scanner := bufio.NewScanner(io.LimitReader(file, keptLimit))
			scanner.Buffer(nil, 2*maxLine)
			for scanner.Scan() {
				f.seen[sha256.Sum256(scanner.Bytes())] = true
			}
			file.Close()
		}
	}
	f.follow(f.generations(maxRolled))
	f.poll()
}

// endCutOffLine completes a line that a crash cut off in the saved file, so
// that the next one does not run into it.
func (f *Follower) endCutOffLine() {
	if len(f.kept) == 0 {
		return
	}
	file := openLog(f.kept[0])
	if file == nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return
	}
	last := make([]byte, 1)
	if _, err := file.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
		_, _ = f.out.Write([]byte("\n"))
	}
}

// generations opens service.log.0 to .last, newest first, before any of them
// is read: a rollover meanwhile then only renames files that are already held.
func (f *Follower) generations(last int) []*os.File {
	var files []*os.File
	var infos []os.FileInfo
next:
	for index := 0; index <= last; index++ {
		file := openLog(f.path(index))
		if file == nil {
			continue
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			continue
		}
		for _, other := range infos {
			if os.SameFile(info, other) {
				file.Close()
				continue next
			}
		}
		files, infos = append(files, file), append(infos, info)
	}
	return files
}

// follow reads the older files completely and stays on the newest.
func (f *Follower) follow(files []*os.File) {
	for index := len(files) - 1; index > 0; index-- {
		var partial []byte
		f.read(files[index], &partial)
		f.line(partial)
		files[index].Close()
	}
	f.file, f.offset, f.partial = nil, 0, f.partial[:0]
	if len(files) > 0 {
		f.file = files[0]
	}
}

// poll reads what was added and moves on after a rollover.
func (f *Follower) poll() {
	if f.file == nil {
		// Nothing was read yet, so every generation is new.
		f.follow(f.generations(maxRolled))
	}
	for f.file != nil {
		f.offset += f.read(f.file, &f.partial)
		current, err := os.Lstat(f.path(0))
		held, heldErr := f.file.Stat()
		if err != nil || heldErr != nil {
			return // between the rename and the new file
		}
		if os.SameFile(current, held) {
			if held.Size() >= f.offset {
				return
			}
			if _, err := f.file.Seek(0, io.SeekStart); err != nil {
				return
			}
			f.offset, f.partial = 0, f.partial[:0]
			continue
		}
		f.read(f.file, &f.partial) // written just before the rename
		f.line(f.partial)
		f.partial = f.partial[:0]
		// Everything newer than the held file is unread. If it is gone, that
		// is every file.
		newer := maxRolled
		for index := 1; index <= maxRolled; index++ {
			if info, err := os.Lstat(f.path(index)); err == nil && os.SameFile(info, held) {
				newer = index - 1
				break
			}
		}
		files := f.generations(newer)
		if len(files) == 0 {
			return // keep the held file, the next poll looks again
		}
		f.close()
		f.follow(files)
	}
}

func (f *Follower) path(index int) string {
	return filepath.Join(f.dir, engineLog+strconv.Itoa(index))
}

func (f *Follower) close() {
	if f.file != nil {
		f.file.Close()
		f.file = nil
	}
}

// openLog opens a regular file without following a symlink.
func openLog(path string) *os.File {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil
	}
	return file
}

// read handles every complete line up to the end of the file and returns the
// number of bytes read. An unfinished line stays in partial.
func (f *Follower) read(source io.Reader, partial *[]byte) int64 {
	var total int64
	buffer := make([]byte, 64<<10)
	for {
		n, err := source.Read(buffer)
		total += int64(n)
		for data := buffer[:n]; len(data) > 0; {
			end := bytes.IndexByte(data, '\n')
			chunk := data
			if end >= 0 {
				chunk = data[:end]
			}
			*partial = append(*partial, chunk[:min(len(chunk), maxLine-len(*partial))]...)
			if end < 0 {
				break
			}
			f.line(*partial)
			*partial = (*partial)[:0]
			data = data[end+1:]
		}
		if err != nil || n == 0 {
			return total
		}
	}
}

func (f *Follower) line(line []byte) {
	if !relevant(line) || f.seen != nil && f.seen[sha256.Sum256(line)] {
		return
	}
	// The writer reports its own failures.
	_, _ = f.out.Write(append(append([]byte(nil), line...), '\n'))
}
