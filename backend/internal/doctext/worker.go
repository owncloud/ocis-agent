package doctext

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// WorkerCommand is the hidden subcommand of the sidecar binary that runs one
// extraction (WorkerMain). It is not part of the command-line interface.
const WorkerCommand = "doctext-worker"

// Exit codes of the worker.
const (
	exitOK         = 0
	exitUnreadable = 10
	exitTimeout    = 11
	exitNotDoc     = 12
)

// maxWorkerInput caps what the worker reads from stdin.
const maxWorkerInput = 64 << 20

// workerMemory is the worker's soft heap limit (the OS limits are set where
// the OS supports them, see setLimits).
const workerMemory = 256 << 20

// addressHeadroom is how much address space the worker may map on Linux
// beyond what it had mapped when it set its limits (the Go runtime alone
// reserves more than 1 GiB there, so a fixed cap would break it). macOS does
// not enforce RLIMIT_AS; there only the Go heap limit applies.
const addressHeadroom = 1 << 30

var (
	workerMu   sync.Mutex
	workerPath string
	workerArgs []string

	// pool caps concurrent extractions; a killed worker keeps its slot
	// until it has exited.
	pool = newSlotPool(2)

	// killGrace is how long after its own deadline a worker may still take
	// before it is killed; childSlack (tests only) lengthens the deadline
	// the worker is told, so that the kill path can be tested.
	killGrace  = time.Second
	childSlack time.Duration

	running atomic.Int64 // workers started and not yet waited for
	lastPID atomic.Int64 // tests only

	// inputDelay (tests only) holds the input back before it is written.
	inputDelay time.Duration
	// feedCloseDelay (tests only) delays the report that the input was
	// handed over.
	feedCloseDelay time.Duration
)

// inputTimeout bounds handing the input to a worker (a pipe write of at
// most maxWorkerInput bytes); the deadline of the conversion starts after.
const inputTimeout = 30 * time.Second

// waitDelay bounds how long Wait waits for the worker's output pipe after it
// exited or was killed.
const waitDelay = 3 * time.Second

// SetWorker sets the executable (and its arguments) that Extract starts for
// every extraction (the sidecar uses UseOwnBinary; tests may set another). An
// empty path disables extraction (Extract refuses every document). A
// relative path is made absolute (the worker runs in "/").
func SetWorker(path string, args ...string) {
	if path != "" {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
	}
	workerMu.Lock()
	defer workerMu.Unlock()
	workerPath, workerArgs = path, append([]string(nil), args...)
}

// UseOwnBinary makes Extract start the running binary with WorkerCommand:
// on Linux through /proc/self/exe (the binary that runs, even if the file
// was replaced since), elsewhere through os.Executable.
func UseOwnBinary() {
	if runtime.GOOS == "linux" {
		workerMu.Lock()
		defer workerMu.Unlock()
		workerPath, workerArgs = "/proc/self/exe", []string{WorkerCommand}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		exe = ""
	}
	SetWorker(exe, WorkerCommand)
}

func worker() (string, []string) {
	workerMu.Lock()
	defer workerMu.Unlock()
	return workerPath, workerArgs
}

// Candidate reports, cheaply and without parsing, whether data may be a
// document Extract converts: it starts like a PDF, a zip or an OLE2 file,
// or it is not text and has a document's extension. Anything else is text
// or binary for the caller.
func Candidate(name string, data []byte) bool {
	if bytes.HasPrefix(data, magicPDF) || bytes.HasPrefix(data, magicZip) || bytes.HasPrefix(data, magicOLE) {
		return true
	}
	return DocumentName(name) && (!utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0)
}

// Extract converts a document to Markdown in a worker process: the sidecar
// binary started again with WorkerCommand, an environment of only
// GOMAXPROCS=1 (no secrets) and OS resource limits; this bounds resources
// and is not a confidentiality boundary (same uid, see Protect). The
// deadline (opt.Timeout plus a grace second) starts once the worker has its
// input; the worker is killed past it or when ctx ends, and always waited
// for; at most two run at once. name is only a hint (its extension
// is passed on). ErrNotDocument means the caller should treat the file as
// text or binary.
func Extract(ctx context.Context, name string, data []byte, opt Options) (Doc, error) {
	exe, args := worker()
	if exe == "" {
		return Doc{}, ErrUnavailable
	}
	if opt.Timeout <= 0 {
		opt.Timeout = DefaultTimeout
	}
	if opt.MaxOutput <= 0 {
		opt.MaxOutput = 2 << 20
	}
	if len(data) > maxWorkerInput {
		return Doc{}, ErrUnreadable
	}
	if err := pool.acquire(ctx, opt.Owner); err != nil {
		return Doc{}, err
	}
	defer pool.release(opt.Owner)

	ext := strings.ToLower(path.Ext(name))
	if len(ext) > 8 || strings.ContainsFunc(ext, func(r rune) bool { return !(r == '.' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) }) {
		ext = ""
	}
	header := fmt.Sprintf("v1 %s %d %d\n", ext+".", opt.MaxOutput, (opt.Timeout + childSlack).Milliseconds())
	cmd := exec.Command(exe, args...)
	cmd.Env = []string{"GOMAXPROCS=1"}
	cmd.Dir = "/"
	cmd.WaitDelay = waitDelay
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return Doc{}, ErrUnavailable
	}
	out := &cappedBuffer{max: opt.MaxOutput + 256}
	cmd.Stdout = out
	if err := cmd.Start(); err != nil { // EAGAIN, ENOMEM, a missing binary
		return Doc{}, ErrUnavailable
	}
	running.Add(1)
	lastPID.Store(int64(cmd.Process.Pid))
	// handedOver is when the worker had its whole input (zero if the write
	// failed); it is set before fed closes
	fed := make(chan struct{})
	var handedOver time.Time
	go func() {
		defer close(fed)
		if inputDelay > 0 {
			time.Sleep(inputDelay)
		}
		_, err := io.Copy(stdin, io.MultiReader(strings.NewReader(header), bytes.NewReader(data)))
		if cerr := stdin.Close(); err == nil && cerr == nil {
			handedOver = time.Now()
		}
		if feedCloseDelay > 0 {
			time.Sleep(feedCloseDelay)
		}
	}()
	waited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		running.Add(-1)
		close(waited)
	}()
	kill := func() {
		_ = cmd.Process.Kill()
		<-waited
		<-fed // the write fails once the pipe is closed
	}
	timer := time.NewTimer(inputTimeout) // first for the hand-over
	var feedEnd time.Time                // when the worker had its input
	defer timer.Stop()
	for feeding := fed; ; {
		select {
		case <-waited:
			// it may have exited while the hand-over was being reported:
			// whether it had its input is what the hand-over recorded
			<-fed
			feedEnd = handedOver
		case <-feeding:
			feeding = nil
			feedEnd = handedOver
			timer.Reset(opt.Timeout + killGrace)
			continue
		case <-timer.C:
			kill()
			return Doc{}, ErrTimeout
		case <-ctx.Done():
			kill()
			if !handedOver.IsZero() { // kill waited for the hand-over to end
				return Doc{}, fmt.Errorf("%w: %w", ErrInterrupted, ctx.Err())
			}
			return Doc{}, ctx.Err()
		}
		break
	}
	if cmd.ProcessState.ExitCode() == -1 { // killed by a signal
		if !feedEnd.IsZero() && time.Since(feedEnd) >= opt.Timeout {
			return Doc{}, ErrTimeout // after the deadline: the kernel's CPU limit
		}
		if feedEnd.IsZero() {
			return Doc{}, ErrUnavailable // before it had the file
		}
		return Doc{}, ErrKilled // before the deadline: the OOM killer
	}
	switch cmd.ProcessState.ExitCode() {
	case exitOK:
	case exitTimeout:
		return Doc{}, ErrTimeout
	case exitNotDoc:
		return Doc{}, ErrNotDocument
	default: // unreadable, a crash, a resource limit
		return Doc{}, ErrUnreadable
	}
	if out.over {
		return Doc{}, ErrUnreadable
	}
	return parseWorkerOutput(out.b.Bytes(), opt.MaxOutput)
}

// cappedBuffer keeps at most max bytes and drops the rest (so the worker
// never blocks on a full pipe).
type cappedBuffer struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.b.Len()+len(p) > c.max {
		c.over = true
		return len(p), nil
	}
	return c.b.Write(p)
}

// parseWorkerOutput reads "<format> <truncated> <notext> <pages> <more>\n<markdown>".
func parseWorkerOutput(b []byte, maxOutput int) (Doc, error) {
	head, md, ok := bytes.Cut(b, []byte("\n"))
	fields := strings.Fields(string(head))
	if !ok || len(fields) != 5 || len(md) > maxOutput || !utf8.Valid(md) {
		return Doc{}, ErrUnreadable
	}
	pages, err := strconv.Atoi(fields[3])
	if err != nil || pages < 0 || pages > defaultLimits().maxPages || (fields[4] != "0" && fields[4] != "1") {
		return Doc{}, ErrUnreadable
	}
	f := Format(fields[0])
	if converters[f] == nil {
		return Doc{}, ErrUnreadable
	}
	return Doc{Format: f, Markdown: string(md), Truncated: fields[1] == "1", NoTextLayer: fields[2] == "1", Pages: pages, PagesMore: fields[4] == "1"}, nil
}

// WorkerMain is the worker process: it sets its resource limits, reads the
// request from stdin, converts it in this process and writes the result to
// stdout. It returns the exit code. It reads no environment and no files.
func WorkerMain(stdin io.Reader, stdout io.Writer) int {
	debug.SetMemoryLimit(workerMemory)
	br := bufio.NewReaderSize(stdin, 64<<10)
	line, err := br.ReadSlice('\n')
	if err != nil {
		return exitUnreadable
	}
	f := strings.Fields(string(line))
	if len(f) != 4 || f[0] != "v1" {
		return exitUnreadable
	}
	maxOut, err1 := strconv.Atoi(f[2])
	ms, err2 := strconv.ParseInt(f[3], 10, 64)
	if err1 != nil || err2 != nil || maxOut <= 0 || maxOut > 64<<20 || ms <= 0 || ms > 10*60*1000 {
		return exitUnreadable
	}
	timeout := time.Duration(ms) * time.Millisecond
	setLimits(timeout)
	data, err := io.ReadAll(io.LimitReader(br, maxWorkerInput+1))
	if err != nil || len(data) > maxWorkerInput {
		return exitUnreadable
	}
	limitFiles() // the input is read: no file may be opened from here on
	doc, err := extractLocal(context.Background(), "file"+strings.TrimSuffix(f[1], "."), data, Options{MaxOutput: maxOut, Timeout: timeout})
	switch {
	case errors.Is(err, ErrNotDocument):
		return exitNotDoc
	case errors.Is(err, ErrTimeout):
		return exitTimeout
	case err != nil:
		return exitUnreadable
	}
	flag := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	if _, err := fmt.Fprintf(stdout, "%s %s %s %d %s\n%s", doc.Format, flag(doc.Truncated), flag(doc.NoTextLayer), doc.Pages, flag(doc.PagesMore), doc.Markdown); err != nil {
		return exitUnreadable
	}
	return exitOK
}

// slotPool hands out a fixed number of worker slots, fairly between owners:
// while another owner waits, an owner holding a slot gets no second one,
// and a freed slot goes to the first waiter holding none (else the first).
type slotPool struct {
	mu      sync.Mutex
	free    int
	held    map[string]int
	waiters []*slotWaiter
}

type slotWaiter struct {
	owner string
	ready chan struct{} // closed when the slot is granted
}

func newSlotPool(n int) *slotPool { return &slotPool{free: n, held: map[string]int{}} }

func (p *slotPool) acquire(ctx context.Context, owner string) error {
	p.mu.Lock()
	if p.free > 0 && (p.held[owner] == 0 || !p.othersWait(owner)) {
		p.take(owner)
		p.mu.Unlock()
		return nil
	}
	w := &slotWaiter{owner: owner, ready: make(chan struct{})}
	p.waiters = append(p.waiters, w)
	p.mu.Unlock()
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
	}
	p.cancel(w)
	return ctx.Err()
}

// cancel withdraws a waiter whose context ended; a slot granted to it
// meanwhile goes back to the pool.
func (p *slotPool) cancel(w *slotWaiter) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-w.ready:
		p.give(w.owner)
	default:
		for i, x := range p.waiters {
			if x == w {
				p.waiters = append(p.waiters[:i], p.waiters[i+1:]...)
				break
			}
		}
		p.grant() // a slot kept idle for this waiter's owner may be due now
	}
}

func (p *slotPool) release(owner string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.give(owner)
}

// give returns owner's slot and hands it on. Callers hold p.mu.
func (p *slotPool) give(owner string) {
	if p.held[owner]--; p.held[owner] <= 0 {
		delete(p.held, owner)
	}
	p.free++
	p.grant()
}

// grant hands free slots to waiters, first to one whose owner holds no
// slot. A free slot may stay idle while every waiter's owner already holds
// one and waiters of more than one owner are queued: the next release
// hands it on, so no owner takes a second slot while another one waits.
// Callers hold p.mu.
func (p *slotPool) grant() {
	for p.free > 0 && len(p.waiters) > 0 {
		pick := -1
		for i, w := range p.waiters {
			if p.held[w.owner] == 0 {
				pick = i
				break
			}
		}
		if pick < 0 {
			if p.othersWait(p.waiters[0].owner) {
				return // every waiter holds a slot: wait for one to end
			}
			pick = 0
		}
		w := p.waiters[pick]
		p.waiters = append(p.waiters[:pick], p.waiters[pick+1:]...)
		p.take(w.owner)
		close(w.ready)
	}
}

func (p *slotPool) take(owner string) {
	p.free--
	p.held[owner]++
}

// othersWait reports a waiter of another owner. Callers hold p.mu.
func (p *slotPool) othersWait(owner string) bool {
	for _, w := range p.waiters {
		if w.owner != owner {
			return true
		}
	}
	return false
}

// inUse returns the slots held (tests).
func (p *slotPool) inUse() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, h := range p.held {
		n += h
	}
	return n
}
