//go:build unix

package doctext

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Converters reachable through Sniff by extension, in the worker too (the
// test binary is the worker).
func init() {
	byExt[".spin"] = "SPIN"
	converters["SPIN"] = func(r *run, _ []byte) {
		for { // ignores the abort flag: only the kill stops it
		}
	}
	byExt[".env"] = "ENV"
	converters["ENV"] = func(r *run, _ []byte) { r.w.block(strings.Join(os.Environ(), "\n")) }
	byExt[".nap"] = "NAP"
	converters["NAP"] = func(r *run, _ []byte) {
		for i := 0; i < 30; i++ {
			r.check()
			time.Sleep(10 * time.Millisecond)
		}
		r.w.block("rested")
	}
	byExt[".limits"] = "LIMITS"
	converters["LIMITS"] = func(r *run, _ []byte) {
		var cpu, fsize, as syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_CPU, &cpu)
		_ = syscall.Getrlimit(syscall.RLIMIT_FSIZE, &fsize)
		_ = syscall.Getrlimit(rlimitAS, &as)
		var nofile syscall.Rlimit
		_ = syscall.Getrlimit(syscall.RLIMIT_NOFILE, &nofile)
		_, err := os.Open("/") // no new file descriptor
		r.w.block(fmt.Sprintf("cpu=%d fsize=%d nofile=%d/%d open=%v oom=%s as=%d vm=%d", cpu.Cur, fsize.Cur, nofile.Cur, nofile.Max, err == nil, oomAtLimit, as.Cur, mappedAtLimit))
	}
	byExt[".peek"] = "PEEK"
	converters["PEEK"] = func(r *run, _ []byte) {
		pid := strconv.Itoa(os.Getppid())
		var out []string
		for _, f := range []string{"environ", "mem", "maps"} {
			_, err := os.ReadFile("/proc/" + pid + "/" + f)
			out = append(out, fmt.Sprintf("%s:%v", f, err == nil))
		}
		r.w.block(strings.Join(out, " "))
	}
	byExt[".xcpu"] = "XCPU"
	converters["XCPU"] = func(r *run, _ []byte) {
		_ = syscall.Setrlimit(syscall.RLIMIT_CPU, &syscall.Rlimit{Cur: 1, Max: 2})
		for { // until the kernel's SIGXCPU
		}
	}
	byExt[".oom"] = "OOM" // as the OOM killer would
	converters["OOM"] = func(*run, []byte) { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL) }
	byExt[".flood"] = "FLOOD"
	converters["FLOOD"] = func(r *run, _ []byte) { _, _ = os.Stdout.WriteString(strings.Repeat("x", 4<<20)) }
}

// binary data with the test extension: Sniff picks the format by the hint
var notText = []byte{0xff, 0x00, 0xfe}

// assertGone checks that the last worker was waited for (no zombie, no
// survivor) and no extraction is running.
func assertGone(t *testing.T) {
	t.Helper()
	if n := running.Load(); n != 0 {
		t.Fatalf("%d workers still running", n)
	}
	if pid := int(lastPID.Load()); pid > 0 {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("worker %d still exists: %v", pid, err)
		}
	}
	if n := pool.inUse(); n != 0 {
		t.Fatalf("%d slots held", n)
	}
}

func TestAWorkerThatIgnoresTheDeadlineIsKilled(t *testing.T) {
	childSlack = time.Minute // the worker's own deadline never fires
	t.Cleanup(func() { childSlack = 0 })
	before := runtime.NumGoroutine()
	start := time.Now()
	_, err := Extract(bg, "/x.spin", notText, Options{Timeout: 300 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 300*time.Millisecond+killGrace+500*time.Millisecond {
		t.Fatalf("took %v", d)
	}
	assertGone(t)
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines %d -> %d", before, after)
	}
}

func TestTheWorkerGetsNoSecrets(t *testing.T) {
	t.Setenv("AGENT_MASTER_KEY", "c2VjcmV0")
	t.Setenv("AGENT_LLM_API_KEY", "sk-secret")
	doc, err := Extract(bg, "/x.env", notText, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Markdown != "GOMAXPROCS=1" {
		t.Fatalf("environment = %q", doc.Markdown)
	}
	assertGone(t)
}

func TestAtMostTwoWorkersRunAtOnce(t *testing.T) {
	var peak atomic.Int64
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				if n := running.Load(); n > peak.Load() {
					peak.Store(n)
				}
				time.Sleep(time.Millisecond)
			}
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if doc, err := Extract(bg, "/x.nap", notText, Options{}); err != nil || doc.Markdown != "rested" {
				t.Errorf("doc = %+v, %v", doc, err)
			}
		}()
	}
	wg.Wait()
	close(stop)
	if p := peak.Load(); p > 2 || p < 1 {
		t.Fatalf("peak = %d", p)
	}
	assertGone(t)
}

func TestWorkerOutcomes(t *testing.T) {
	if _, err := Extract(bg, "/x.flood", notText, Options{MaxOutput: 1000}); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("flood: %v", err)
	}
	if _, err := Extract(bg, "/a.txt", []byte("plain text"), Options{}); !errors.Is(err, ErrNotDocument) {
		t.Fatalf("text: %v", err)
	}
	if _, err := Extract(bg, "/a.docx", []byte("PK\x03\x04broken"), Options{}); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("broken: %v", err)
	}
	SetWorker("")
	_, err := Extract(bg, "/a.docx", []byte("PK\x03\x04"), Options{})
	UseOwnBinary()
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no worker: %v", err)
	}
	assertGone(t)
}

func TestCandidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want bool
	}{
		{"/a.pdf", []byte("%PDF-1.7"), true},
		{"/a", []byte("PK\x03\x04"), true},
		{"/a.docx", notText, true},
		{"/a.docx", []byte("text"), false},
		{"/a.bin", notText, false},
		{"/a.md", []byte("# x"), false},
	} {
		if got := Candidate(tc.name, tc.data); got != tc.want {
			t.Errorf("Candidate(%s) = %v", tc.name, got)
		}
	}
}

func TestHostilePDFsEndWithinTheDeadline(t *testing.T) {
	for name, data := range map[string][]byte{
		"objstm":         objStmPDF(256, 1, false, false),
		"objstm-layers":  objStmPDF(256, 3, false, false),
		"smuggle":        objStmPDF(64, 1, true, true),
		"smuggle-layers": objStmPDF(256, 3, true, true),
	} {
		t.Run(name, func(t *testing.T) {
			// in this process, the static checks refuse them at once
			if _, err := extract(bg, FormatPDF, data, Options{Timeout: 2 * time.Second}, defaultLimits()); !errors.Is(err, ErrUnreadable) {
				t.Fatalf("in process: %v", err)
			}
			// and the worker ends within the deadline whatever happens
			const timeout = time.Second
			start := time.Now()
			_, err := Extract(bg, "/h.pdf", data, Options{Timeout: timeout})
			if err == nil {
				t.Fatal("a hostile PDF must not convert")
			}
			if d := time.Since(start); d > timeout+killGrace+500*time.Millisecond {
				t.Fatalf("took %v", d)
			}
			assertGone(t)
		})
	}
}

func TestARelativeWorkerPathIsMadeAbsolute(t *testing.T) {
	SetWorker("./x", WorkerCommand)
	exe, _ := worker()
	UseOwnBinary()
	if !strings.HasPrefix(exe, "/") {
		t.Fatalf("path = %q", exe)
	}
}

func TestTheWorkerSetsItsLimits(t *testing.T) {
	doc, err := Extract(bg, "/x.limits", notText, Options{Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("cpu=5 fsize=0 nofile=%d/%d open=false oom=", workerFiles, workerFiles)
	if runtime.GOOS == "linux" {
		want += "1000 "
	} else {
		want += " "
	}
	if !strings.HasPrefix(doc.Markdown, want) {
		t.Fatalf("limits = %q, want prefix %q", doc.Markdown, want)
	}
	if runtime.GOOS != "linux" {
		return
	}
	// The Go runtime alone reserves more than 1 GiB of address space, so the
	// cap is what the worker had mapped when it set it plus the headroom.
	var as, vm uint64
	if _, err := fmt.Sscanf(strings.TrimPrefix(doc.Markdown, want), "as=%d vm=%d", &as, &vm); err != nil {
		t.Fatalf("limits = %q: %v", doc.Markdown, err)
	}
	if vm == 0 || as <= vm || as-vm > addressHeadroom {
		t.Fatalf("address space cap %d for %d mapped bytes, want at most %d more", as, vm, uint64(addressHeadroom))
	}
}

// A real conversion needs new mappings after the cap is set (the runtime's
// profiling buckets, heap arenas): every fixture converts on every try.
func TestConversionsSucceedUnderTheAddressSpaceCap(t *testing.T) {
	data, err := os.ReadFile("testdata/letter.pdf")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := Extract(bg, "/letter.pdf", data, Options{MaxOutput: 1 << 20}); err != nil {
			t.Fatalf("try %d: %v", i, err)
		}
	}
}

// The kill timer starts once the worker has its input: a slow hand-over
// (a loaded host) does not count against the file's deadline.
func TestTheDeadlineStartsWhenTheInputIsDelivered(t *testing.T) {
	inputDelay = 2500 * time.Millisecond
	t.Cleanup(func() { inputDelay = 0 })
	doc, err := Extract(bg, "/x.nap", notText, Options{Timeout: time.Second})
	if err != nil || doc.Markdown != "rested" {
		t.Fatalf("doc %q, err %v", doc.Markdown, err)
	}
	assertGone(t)
}

// On Linux the parent process is not dumpable, so a worker (same uid)
// cannot read its environment or memory; the isolation is still about
// resources, not confidentiality.
func TestTheWorkerCannotReadTheParent(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PR_SET_DUMPABLE is Linux only")
	}
	doc, err := Extract(bg, "/x.peek", notText, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Markdown != "environ:false mem:false maps:false" {
		t.Fatalf("worker sees %q", doc.Markdown)
	}
}

func TestTheWorkerIsTheRunningBinary(t *testing.T) {
	exe, args := worker()
	if runtime.GOOS == "linux" && exe != "/proc/self/exe" {
		t.Fatalf("worker %q", exe)
	}
	if len(args) != 1 || args[0] != WorkerCommand {
		t.Fatalf("args %q", args)
	}
}

// A worker the kernel stops at its CPU limit after the deadline has
// passed timed out; it did not find the file unreadable.
func TestAWorkerStoppedAtItsCPULimitTimedOut(t *testing.T) {
	childSlack, killGrace = time.Minute, 10*time.Second
	t.Cleanup(func() { childSlack, killGrace = 0, time.Second })
	if runtime.GOOS != "linux" {
		t.Skip("only Linux kills at the hard CPU limit (Go ignores SIGXCPU)")
	}
	start := time.Now()
	_, err := Extract(bg, "/x.xcpu", notText, Options{Timeout: 200 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Fatalf("took %v: the parent killed it, not the kernel", d)
	}
	assertGone(t)
}

// A worker that cannot start, or that the kernel kills before the deadline
// (the OOM killer), says nothing about the file.
func TestAWorkerThatCannotRunIsUnavailable(t *testing.T) {
	SetWorker("/nonexistent/ocis-agent", WorkerCommand)
	_, err := Extract(bg, "/a.docx", []byte("PK\x03\x04"), Options{})
	UseOwnBinary()
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing binary: %v", err)
	}
	if errors.Is(err, ErrKilled) {
		t.Fatal("a start failure is not a kill")
	}
	// killed after it got the file: still unavailable, but it did run
	if _, err := Extract(bg, "/x.oom", notText, Options{}); !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrKilled) {
		t.Fatalf("killed: %v", err)
	}
	assertGone(t)
}

// waitFor waits until the pool has n waiters (no fixed sleeps).
func waitFor(t *testing.T, p *slotPool, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; {
		p.mu.Lock()
		got := len(p.waiters)
		p.mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d waiters, want %d", got, n)
		}
		runtime.Gosched()
	}
}

func acquireAsync(p *slotPool, ctx context.Context, owner string) <-chan error {
	ch := make(chan error, 1)
	go func() { ch <- p.acquire(ctx, owner) }()
	return ch
}

// While another owner waits, an owner holding a slot gets no second one;
// a freed slot goes to the first waiter that holds none.
func TestSlotPoolIsFair(t *testing.T) {
	p := newSlotPool(2)
	for i := 0; i < 2; i++ {
		if err := p.acquire(bg, "a"); err != nil {
			t.Fatal(err)
		}
	}
	a3 := acquireAsync(p, bg, "a")
	waitFor(t, p, 1)
	b1 := acquireAsync(p, bg, "b")
	waitFor(t, p, 2)
	p.release("a")
	if err := <-b1; err != nil {
		t.Fatal(err)
	}
	select {
	case <-a3:
		t.Fatal("a got a second slot while b waited")
	default:
	}
	p.release("b")
	if err := <-a3; err != nil {
		t.Fatal(err)
	}
	p.release("a")
	p.release("a")
	if n := p.inUse(); n != 0 || len(p.held) != 0 {
		t.Fatalf("in use %d, held %v", n, p.held)
	}
}

// A waiter that gives up leaves the queue; the others still get slots.
func TestSlotPoolWaiterCancels(t *testing.T) {
	p := newSlotPool(1)
	if err := p.acquire(bg, "a"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	gone := acquireAsync(p, ctx, "b")
	waitFor(t, p, 1)
	c1 := acquireAsync(p, bg, "c")
	waitFor(t, p, 2)
	cancel()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	waitFor(t, p, 1)
	p.release("a")
	if err := <-c1; err != nil {
		t.Fatal(err)
	}
	p.release("c")
	if p.inUse() != 0 || len(p.held) != 0 || len(p.waiters) != 0 {
		t.Fatalf("held %v, waiters %d", p.held, len(p.waiters))
	}
}

// A waiter granted a slot just as it gave up hands the slot back (to the
// next waiter) and leaves no count behind.
func TestSlotPoolCancelAfterGrant(t *testing.T) {
	p := newSlotPool(1)
	if err := p.acquire(bg, "a"); err != nil {
		t.Fatal(err)
	}
	w := &slotWaiter{owner: "b", ready: make(chan struct{})}
	next := &slotWaiter{owner: "c", ready: make(chan struct{})}
	p.mu.Lock()
	p.waiters = append(p.waiters, w, next)
	p.mu.Unlock()
	p.release("a") // grants w
	<-w.ready
	p.cancel(w) // its context ended at the same moment
	<-next.ready
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.held["b"]; ok || p.held["c"] != 1 || p.free != 0 {
		t.Fatalf("held %v, free %d", p.held, p.free)
	}
}

// A worker that exits while the hand-over is still being noticed (both
// ready at once) is classified by whether it got its input, not by which
// event the parent saw first.
func TestAKillJustAfterTheHandOverIsAKill(t *testing.T) {
	feedCloseDelay = 300 * time.Millisecond
	t.Cleanup(func() { feedCloseDelay = 0 })
	if _, err := Extract(bg, "/x.oom", notText, Options{}); !errors.Is(err, ErrKilled) {
		t.Fatalf("err = %v", err)
	}
	assertGone(t)
}

// A slot kept idle for fairness goes to the remaining waiter once the
// other owner's waiter gives up.
func TestSlotPoolCancelHandsOnAnIdleSlot(t *testing.T) {
	p := newSlotPool(3)
	for _, o := range []string{"a", "b", "c"} {
		if err := p.acquire(bg, o); err != nil {
			t.Fatal(err)
		}
	}
	a2 := acquireAsync(p, bg, "a")
	waitFor(t, p, 1)
	ctx, cancel := context.WithCancel(bg)
	b2 := acquireAsync(p, ctx, "b")
	waitFor(t, p, 2)
	p.release("c") // idle: both waiters' owners hold a slot
	cancel()
	if err := <-b2; !errors.Is(err, context.Canceled) {
		t.Fatalf("b: %v", err)
	}
	select {
	case err := <-a2:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the idle slot was not handed on")
	}
}

// A request that ends after the worker had its input is an interrupted
// conversion (work was done); one that ends before is not.
func TestAnEndedRequestSaysWhetherTheWorkerRan(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 300*time.Millisecond)
	defer cancel()
	_, err := Extract(ctx, "/x.spin", notText, Options{Timeout: 5 * time.Second})
	if !errors.Is(err, ErrInterrupted) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("after the hand-over: %v", err)
	}
	assertGone(t)
	inputDelay = 2 * time.Second
	t.Cleanup(func() { inputDelay = 0 })
	ctx2, cancel2 := context.WithTimeout(bg, 300*time.Millisecond)
	defer cancel2()
	_, err = Extract(ctx2, "/x.spin", notText, Options{Timeout: 5 * time.Second})
	if errors.Is(err, ErrInterrupted) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("before the hand-over: %v", err)
	}
	assertGone(t)
}

func TestWorkerOutputPageCountIsChecked(t *testing.T) {
	if d, err := parseWorkerOutput([]byte("PDF 0 1 7 0\ntext"), 100); err != nil || d.Pages != 7 || !d.NoTextLayer || d.PagesMore {
		t.Fatalf("%+v %v", d, err)
	}
	if d, err := parseWorkerOutput([]byte("PDF 0 1 7 1\ntext"), 100); err != nil || !d.PagesMore {
		t.Fatalf("%+v %v", d, err)
	}
	for _, bad := range []string{"PDF 0 1 7\ntext", "PDF 0 1 -1 0\ntext", "PDF 0 1 x 0\ntext", "PDF 0 1 999999 0\ntext", "PDF 0 1 7 2\ntext"} {
		if _, err := parseWorkerOutput([]byte(bad), 100); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
