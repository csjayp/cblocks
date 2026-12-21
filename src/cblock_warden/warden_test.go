package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// fakeRuntime stands in for cblockd. Instances run until signalled; those
// in ignoreStop only go away when killed.
type fakeRuntime struct {
	mu          sync.Mutex
	next        int
	running     map[string]bool
	images      map[string]string // instance ID -> image
	launches    map[string]int    // image -> times launched
	signals     []string
	ignoreStop  map[string]bool // images that ignore SIGTERM
	launchDelay time.Duration
	runningErr  error
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{
		running:    make(map[string]bool),
		images:     make(map[string]string),
		launches:   make(map[string]int),
		ignoreStop: make(map[string]bool),
	}
}

func imageOf(args []string) string {
	for k := 0; k < len(args)-1; k++ {
		if args[k] == "--name" {
			return args[k+1]
		}
	}
	return ""
}

func (f *fakeRuntime) Launch(args []string) (string, error) {
	// Widen the window in which two wardens could both decide to
	// launch the same service.
	time.Sleep(f.launchDelay)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	id := fmt.Sprintf("%010x", f.next)
	img := imageOf(args)
	f.running[id] = true
	f.images[id] = img
	f.launches[img]++
	return id, nil
}

func (f *fakeRuntime) Running() (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runningErr != nil {
		return nil, f.runningErr
	}
	ids := make(map[string]bool)
	for id := range f.running {
		ids[id] = true
	}
	return ids, nil
}

func (f *fakeRuntime) Signal(id string, kill bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	img := f.images[id]
	if kill {
		f.signals = append(f.signals, "kill "+img)
	} else {
		f.signals = append(f.signals, "stop "+img)
	}
	if kill || !f.ignoreStop[img] {
		delete(f.running, id)
	}
	return nil
}

// restartCblockd drops every instance, as a cblockd restart does.
func (f *fakeRuntime) restartCblockd() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = make(map[string]bool)
}

func (f *fakeRuntime) launchCount(img string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.launches[img]
}

func (f *fakeRuntime) runningCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.running)
}

func mustServices(t *testing.T, manifest string) []Service {
	t.Helper()
	var gcfg Config
	if err := yaml.Unmarshal([]byte(manifest), &gcfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	svcs, err := Services(gcfg, "/usr/local/bin/cblock")
	if err != nil {
		t.Fatalf("Services: %v", err)
	}
	return svcs
}

func newTestWarden(t *testing.T, rt Runtime, statePath string) (*Warden, *bytes.Buffer) {
	t.Helper()
	var logbuf bytes.Buffer
	w := NewWarden(rt, statePath)
	w.StopTimeout = 50 * time.Millisecond
	w.PollInterval = time.Millisecond
	w.Log = log.New(&logbuf, "", 0)
	return w, &logbuf
}

func readState(t *testing.T, path string) State {
	t.Helper()
	var st State
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading state: %v", err)
	}
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("parsing state: %v", err)
	}
	return st
}

// Two manifests that both define mail/postfix.
const manifestA = `
cellblocks:
  - name: dovecot
    group: mail
    image: dovecot
  - name: postfix
    group: mail
    image: postfix
`

const manifestB = `
cellblocks:
  - name: postfix
    group: mail
    image: postfix-b
  - name: nginx
    group: web
    image: nginx
`

const pathA = "/usr/local/etc/a.yaml"
const pathB = "/usr/local/etc/b.yaml"

func TestServiceKeys(t *testing.T) {
	svcs := mustServices(t, `
cellblocks:
  - image: base:14.3
  - image: postfix:latest
    group: mail
  - name: relay
    group: mail
    image: postfix:latest
`)
	want := []string{"base", "mail/postfix", "mail/relay"}
	for k, svc := range svcs {
		if svc.Key != want[k] {
			t.Errorf("service %d: key %q, want %q", k, svc.Key, want[k])
		}
	}
}

func TestServicesRejectsDuplicateKey(t *testing.T) {
	testCases := []struct {
		name     string
		manifest string
	}{
		{"same image twice, no names", `
cellblocks:
  - image: nginx
  - image: nginx:1.27
`},
		{"same name in one group", `
cellblocks:
  - name: smtp
    group: mail
    image: postfix
  - name: smtp
    group: mail
    image: exim
`},
		{"explicit name equal to default name", `
cellblocks:
  - image: postfix
    group: mail
  - name: postfix
    group: mail
    image: exim
`},
	}
	for _, tt := range testCases {
		var gcfg Config
		if err := yaml.Unmarshal([]byte(tt.manifest), &gcfg); err != nil {
			t.Fatalf("%s: unmarshal: %v", tt.name, err)
		}
		if _, err := Services(gcfg, "cblock"); err == nil {
			t.Errorf("%s: duplicate key accepted", tt.name)
		}
	}
}

func TestServicesAllowsSameNameInDifferentGroups(t *testing.T) {
	svcs := mustServices(t, `
cellblocks:
  - name: postfix
    group: mail
    image: postfix
  - name: postfix
    group: mail-test
    image: postfix
`)
	if svcs[0].Key != "mail/postfix" || svcs[1].Key != "mail-test/postfix" {
		t.Errorf("keys %q and %q", svcs[0].Key, svcs[1].Key)
	}
}

func TestServicesRejectsInvalidNames(t *testing.T) {
	for _, m := range []string{
		"cellblocks:\n  - name: a/b\n    image: x\n",
		"cellblocks:\n  - group: a/b\n    image: x\n",
		"cellblocks:\n  - name: -x\n    image: x\n",
		"cellblocks:\n  - image: ':tag'\n",
	} {
		var gcfg Config
		if err := yaml.Unmarshal([]byte(m), &gcfg); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if _, err := Services(gcfg, "cblock"); err == nil {
			t.Errorf("accepted %q", m)
		}
	}
}

func TestSelectServices(t *testing.T) {
	svcs := mustServices(t, `
cellblocks:
  - name: dkim
    group: mail
    image: dkim
  - name: postfix
    group: mail
    image: postfix
  - image: nginx
`)
	testCases := []struct {
		target string
		want   []string
		err    bool
	}{
		{"", []string{"mail/dkim", "mail/postfix", "nginx"}, false},
		{"mail", []string{"mail/dkim", "mail/postfix"}, false},
		{"mail/postfix", []string{"mail/postfix"}, false},
		{"nginx", []string{"nginx"}, false},
		{"web", nil, true},
		{"mail/spamd", nil, true},
	}
	for _, tt := range testCases {
		sel, err := SelectServices(svcs, tt.target)
		if tt.err {
			if err == nil {
				t.Errorf("%q: no error", tt.target)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", tt.target, err)
		}
		got := make([]string, 0)
		for _, svc := range sel {
			got = append(got, svc.Key)
		}
		if strings.Join(got, ",") != strings.Join(tt.want, ",") {
			t.Errorf("%q: got %v, want %v", tt.target, got, tt.want)
		}
	}
}

func TestStartIsIdempotent(t *testing.T) {
	rt := newFakeRuntime()
	state := filepath.Join(t.TempDir(), "state.json")
	w, _ := newTestWarden(t, rt, state)
	svcs := mustServices(t, manifestA)
	for run := 0; run < 3; run++ {
		if failed, err := w.Start(svcs, pathA); err != nil || failed != 0 {
			t.Fatalf("run %d: failed %d, err %v", run, failed, err)
		}
	}
	if rt.launchCount("dovecot") != 1 || rt.launchCount("postfix") != 1 {
		t.Errorf("launches: %v", rt.launches)
	}
}

// The same key in two manifests is launched once, by whichever manifest
// starts first, and the state file records that manifest.
func TestUniqueAcrossManifests(t *testing.T) {
	rt := newFakeRuntime()
	state := filepath.Join(t.TempDir(), "state.json")
	w, logbuf := newTestWarden(t, rt, state)
	if _, err := w.Start(mustServices(t, manifestA), pathA); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Start(mustServices(t, manifestB), pathB); err != nil {
		t.Fatal(err)
	}
	if n := rt.launchCount("postfix") + rt.launchCount("postfix-b"); n != 1 {
		t.Errorf("mail/postfix launched %d times", n)
	}
	if rt.launchCount("postfix-b") != 0 {
		t.Errorf("manifest B launched its own mail/postfix")
	}
	if rt.launchCount("nginx") != 1 {
		t.Errorf("web/nginx launched %d times", rt.launchCount("nginx"))
	}
	st := readState(t, state)
	if st.Services["mail/postfix"].Manifest != pathA {
		t.Errorf("mail/postfix recorded from %q", st.Services["mail/postfix"].Manifest)
	}
	if st.Services["web/nginx"].Manifest != pathB {
		t.Errorf("web/nginx recorded from %q", st.Services["web/nginx"].Manifest)
	}
	if !strings.Contains(logbuf.String(), "mail/postfix: also defined in "+pathA) {
		t.Errorf("no warning about the second definition:\n%s", logbuf.String())
	}
}

// Wardens running at the same time with different manifests still launch
// each key once: the state file lock serializes them.
func TestUniqueAcrossManifestsConcurrent(t *testing.T) {
	rt := newFakeRuntime()
	rt.launchDelay = 5 * time.Millisecond
	state := filepath.Join(t.TempDir(), "state.json")
	svcsA := mustServices(t, manifestA)
	svcsB := mustServices(t, manifestB)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for k := 0; k < 16; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			w, _ := newTestWarden(t, rt, state)
			var err error
			if k%2 == 0 {
				_, err = w.Start(svcsA, pathA)
			} else {
				_, err = w.Start(svcsB, pathB)
			}
			if err != nil {
				errs <- err
			}
		}(k)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if n := rt.launchCount("postfix") + rt.launchCount("postfix-b"); n != 1 {
		t.Errorf("mail/postfix launched %d times", n)
	}
	if rt.launchCount("dovecot") != 1 || rt.launchCount("nginx") != 1 {
		t.Errorf("launches: %v", rt.launches)
	}
	if n := rt.runningCount(); n != 3 {
		t.Errorf("%d instances running, want 3", n)
	}
	if n := len(readState(t, state).Services); n != 3 {
		t.Errorf("%d services recorded, want 3", n)
	}
}

// Once the manifest that launched a key stops it, another manifest that
// defines the key may launch its own.
func TestKeyFreedByStop(t *testing.T) {
	rt := newFakeRuntime()
	state := filepath.Join(t.TempDir(), "state.json")
	w, _ := newTestWarden(t, rt, state)
	a := mustServices(t, manifestA)
	if _, err := w.Start(a, pathA); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Stop(a, pathA); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Start(mustServices(t, manifestB), pathB); err != nil {
		t.Fatal(err)
	}
	if rt.launchCount("postfix-b") != 1 {
		t.Errorf("manifest B did not launch mail/postfix after A stopped it")
	}
	if got := readState(t, state).Services["mail/postfix"].Manifest; got != pathB {
		t.Errorf("mail/postfix recorded from %q", got)
	}
}

// After a cblockd restart the recorded instances are gone, so start
// launches everything again.
func TestStaleStateIsRelaunched(t *testing.T) {
	rt := newFakeRuntime()
	state := filepath.Join(t.TempDir(), "state.json")
	w, _ := newTestWarden(t, rt, state)
	svcs := mustServices(t, manifestA)
	if _, err := w.Start(svcs, pathA); err != nil {
		t.Fatal(err)
	}
	old := readState(t, state).Services["mail/postfix"].ID
	rt.restartCblockd()
	if _, err := w.Start(svcs, pathA); err != nil {
		t.Fatal(err)
	}
	if rt.launchCount("postfix") != 2 {
		t.Errorf("postfix launched %d times, want 2", rt.launchCount("postfix"))
	}
	if readState(t, state).Services["mail/postfix"].ID == old {
		t.Errorf("state still records the old instance")
	}
}

// If warden cannot list the running instances it launches nothing:
// otherwise every recorded instance would look dead.
func TestNoLaunchWithoutInstanceList(t *testing.T) {
	rt := newFakeRuntime()
	state := filepath.Join(t.TempDir(), "state.json")
	w, _ := newTestWarden(t, rt, state)
	rt.runningErr = fmt.Errorf("cblockd is not running")
	if _, err := w.Start(mustServices(t, manifestA), pathA); err == nil {
		t.Fatal("start succeeded")
	}
	if rt.launchCount("postfix") != 0 || rt.launchCount("dovecot") != 0 {
		t.Errorf("launched: %v", rt.launches)
	}
}

func TestStopReverseOrderAndKill(t *testing.T) {
	rt := newFakeRuntime()
	rt.ignoreStop["postfix"] = true
	state := filepath.Join(t.TempDir(), "state.json")
	w, _ := newTestWarden(t, rt, state)
	svcs := mustServices(t, manifestA)
	if _, err := w.Start(svcs, pathA); err != nil {
		t.Fatal(err)
	}
	failed, err := w.Stop(svcs, pathA)
	if err != nil || failed != 0 {
		t.Fatalf("failed %d, err %v", failed, err)
	}
	want := "stop postfix,kill postfix,stop dovecot"
	if got := strings.Join(rt.signals, ","); got != want {
		t.Errorf("signals %q, want %q", got, want)
	}
	if rt.runningCount() != 0 {
		t.Errorf("%d instances still running", rt.runningCount())
	}
	if n := len(readState(t, state).Services); n != 0 {
		t.Errorf("%d services still recorded", n)
	}
}

func TestRestartGroup(t *testing.T) {
	rt := newFakeRuntime()
	state := filepath.Join(t.TempDir(), "state.json")
	w, _ := newTestWarden(t, rt, state)
	all := mustServices(t, `
cellblocks:
  - name: dkim
    group: mail
    image: dkim
  - name: postfix
    group: mail
    image: postfix
  - name: nginx
    group: web
    image: nginx
`)
	if _, err := w.Start(all, pathA); err != nil {
		t.Fatal(err)
	}
	before := readState(t, state).Services
	mail, err := SelectServices(all, "mail")
	if err != nil {
		t.Fatal(err)
	}
	if failed, err := w.Restart(mail, pathA); err != nil || failed != 0 {
		t.Fatalf("failed %d, err %v", failed, err)
	}
	after := readState(t, state).Services
	for _, key := range []string{"mail/dkim", "mail/postfix"} {
		if after[key].ID == before[key].ID {
			t.Errorf("%s was not restarted", key)
		}
	}
	if after["web/nginx"].ID != before["web/nginx"].ID {
		t.Errorf("web/nginx was restarted")
	}
	if rt.launchCount("nginx") != 1 {
		t.Errorf("nginx launched %d times", rt.launchCount("nginx"))
	}
	if n := rt.runningCount(); n != 3 {
		t.Errorf("%d instances running, want 3", n)
	}
}

func TestParseLaunchID(t *testing.T) {
	id, err := ParseLaunchID("cellblock: container launched: instance: 3f9a01c2be\n")
	if err != nil || id != "3f9a01c2be" {
		t.Errorf("got %q, %v", id, err)
	}
	if _, err := ParseLaunchID("cblock: failed to spawn container\n"); err == nil {
		t.Errorf("no error for output without an ID")
	}
}

func TestParseInstances(t *testing.T) {
	out := "3f9a01c2be  postfix         /dev/pts/1   1234    regular           12s\n" +
		"a17c55d0e4  dovecot         /dev/pts/2   1240    regular            9s\n" +
		"cblock: some warning\n\n"
	ids := ParseInstances(out)
	if len(ids) != 2 || !ids["3f9a01c2be"] || !ids["a17c55d0e4"] {
		t.Errorf("got %v", ids)
	}
}
