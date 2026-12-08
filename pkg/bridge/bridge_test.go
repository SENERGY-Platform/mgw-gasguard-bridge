/*
 * Copyright 2026 InfAI (CC SES)
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package bridge

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SENERGY-Platform/mgw-gasguard-bridge/pkg/config"
)

const testTopic = "gasguard/01"

// fakeGuard emulates the HTTP interface of a gasGuard.
type fakeGuard struct {
	mu          sync.Mutex
	reading     string
	cms         string // empty: field absent
	pwAnswer    string
	postStatus  int
	postBody    string
	postAction  string // "", "ignore", "hangup", "redirect"
	storeAs     string // reading the device keeps after a set, empty: the posted value
	getDelay    time.Duration
	getFailures int
	delay       time.Duration
	log         []string
	inFlight    atomic.Int32
	overlap     atomic.Bool
}

func (f *fakeGuard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.inFlight.Add(1) > 1 {
		f.overlap.Store(true)
	}
	defer f.inFlight.Add(-1)
	time.Sleep(f.delay)
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/load_einstellungen":
		f.log = append(f.log, "GET")
		time.Sleep(f.getDelay)
		if f.getFailures > 0 {
			f.getFailures--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		cms := ""
		if f.cms != "" {
			cms = `,"cms":` + f.cms
		}
		fmt.Fprintf(w, `{"zs":%s%s,"other":"x"}`, f.reading, cms)
	case r.Method == http.MethodPost && r.URL.Path == "/check_pw":
		f.log = append(f.log, "PW:"+r.Header.Get("Content-Type")+":"+string(body))
		_, _ = io.WriteString(w, f.pwAnswer)
	case r.Method == http.MethodPost && r.URL.Path == "/zaehlerstand_setzen":
		f.log = append(f.log, "POST:"+r.Header.Get("Content-Type")+":"+string(body))
		switch f.postAction {
		case "hangup":
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		case "redirect":
			http.Redirect(w, r, "/zaehlerstand_setzen", http.StatusTemporaryRedirect)
			return
		case "":
			values, _ := url.ParseQuery(string(body))
			f.reading = values.Get("zaehlerstand")
			if f.storeAs != "" {
				f.reading = f.storeAs
			}
		}
		if f.postStatus != 0 {
			w.WriteHeader(f.postStatus)
		}
		_, _ = io.WriteString(w, f.postBody)
	default:
		f.log = append(f.log, "UNEXPECTED:"+r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeGuard) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

type published struct {
	topic    string
	qos      byte
	retained bool
	payload  string
}

type fakePublisher struct {
	mu   sync.Mutex
	msgs []published
}

func (p *fakePublisher) Publish(topic string, qos byte, retained bool, payload []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.msgs = append(p.msgs, published{topic, qos, retained, string(payload)})
	return nil
}

func (p *fakePublisher) all() []published {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]published(nil), p.msgs...)
}

type harness struct {
	guard  *fakeGuard
	pub    *fakePublisher
	bridge *Bridge
	done   chan bool
	logs   *bytes.Buffer
}

func newHarness(t *testing.T, guard *fakeGuard, password string) *harness {
	t.Helper()
	if guard.postBody == "" && guard.postAction == "" {
		guard.postBody = "OK"
	}
	srv := httptest.NewServer(guard)
	t.Cleanup(srv.Close)
	h := &harness{guard: guard, pub: &fakePublisher{}, done: make(chan bool, 16), logs: &bytes.Buffer{}}
	logger := slog.New(slog.NewJSONHandler(&lockedWriter{w: h.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	settings := Settings{
		Password:       password,
		HttpTimeout:    5 * time.Second,
		ApplyTolerance: 5,
		MaxReading:     99999999,
		MaxCommandAge:  time.Minute,
		PublishLive:    true,
		GetAttempts:    3,
	}
	devices := []config.Device{{Topic: testTopic, Address: strings.TrimPrefix(srv.URL, "http://")}}
	h.bridge = New(h.pub, settings, devices, logger)
	h.bridge.done = func(_ string, ok bool) { h.done <- ok }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.bridge.Run(ctx)
	return h
}

func (h *harness) send(payload string) {
	h.bridge.HandleMessage(testTopic+CommandSuffix, false, []byte(payload))
}

func (h *harness) wait(t *testing.T) bool {
	t.Helper()
	select {
	case ok := <-h.done:
		return ok
	case <-time.After(10 * time.Second):
		t.Fatal("command did not finish")
		return false
	}
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

const formType = "application/x-www-form-urlencoded"

func TestSuccess(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "100000.5", cms: "0.1"}, "")
	h.send("100349.8")
	if !h.wait(t) {
		t.Fatal("command failed")
	}
	wantReq := []string{"GET", "POST:" + formType + ":zaehlerstand=100349.8", "GET"}
	if got := h.guard.requests(); !reflect.DeepEqual(got, wantReq) {
		t.Errorf("requests = %v, want %v", got, wantReq)
	}
	want := []published{
		{testTopic + "/stat/GasStand", 2, false, `{"GasStand":{"Alt":100000.5,"Neu":100349.8}}`},
		{testTopic + "/KORREKTUR", 2, false, `{"Art":"Stand","StandAlt":100000.5,"StandNeu":100349.8,"TeilerAlt":10,"TeilerNeu":10}`},
		{testTopic + "/live", 2, false, `{"counter":100349.8}`},
	}
	if got := h.pub.all(); !reflect.DeepEqual(got, want) {
		t.Errorf("published = %v, want %v", got, want)
	}
}

func TestPublishLiveDisabled(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "1"}, "")
	h.bridge.settings.PublishLive = false
	h.send("2")
	if !h.wait(t) {
		t.Fatal("command failed")
	}
	for _, m := range h.pub.all() {
		if strings.HasSuffix(m.topic, LiveSuffix) {
			t.Errorf("unexpected live message %v", m)
		}
	}
	if n := len(h.pub.all()); n != 2 {
		t.Errorf("published %d messages, want 2", n)
	}
}

func TestPasswordCheckedFirst(t *testing.T) {
	const pw = "s3cret pw&x=1"
	h := newHarness(t, &fakeGuard{reading: "5", pwAnswer: "OK"}, pw)
	h.send("7")
	if !h.wait(t) {
		t.Fatal("command failed")
	}
	want := []string{"GET", "PW:text/plain;charset=UTF-8:" + pw, "POST:" + formType + ":zaehlerstand=7", "GET"}
	if got := h.guard.requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	if strings.Contains(h.logs.String(), "s3cret") {
		t.Error("password appears in the log")
	}
}

func TestWrongPasswordStopsBeforePost(t *testing.T) {
	const pw = "wrong-secret"
	h := newHarness(t, &fakeGuard{reading: "5", pwAnswer: "FAIL"}, pw)
	h.send("7")
	if h.wait(t) {
		t.Fatal("command succeeded")
	}
	want := []string{"GET", "PW:text/plain;charset=UTF-8:" + pw}
	if got := h.guard.requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	if got := h.pub.all(); len(got) != 0 {
		t.Errorf("published %v, want nothing", got)
	}
	if strings.Contains(h.logs.String(), pw) {
		t.Error("password appears in the log")
	}
}

func TestNoPasswordSkipsCheck(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "5", pwAnswer: "OK"}, "")
	h.send("7")
	h.wait(t)
	for _, r := range h.guard.requests() {
		if strings.HasPrefix(r, "PW:") {
			t.Errorf("check_pw called without a configured password: %v", h.guard.requests())
		}
	}
}

func TestInvalidPayloadsCauseNoRequest(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "5"}, "")
	for _, p := range []string{"abc", "1,5", "-1", "NaN", "Infinity", "100000000", "99999999.0004", "", "  ", "1.5 m3",
		`{"v":1}`, "[1]", "0x10", "1_000", "+1", "01", "1e9999", `"1,5"`, `" 1"`, "null", "true"} {
		h.send(p)
	}
	h.bridge.HandleMessage(testTopic+CommandSuffix, true, []byte("8"))
	h.bridge.HandleMessage("gasguard/02/cmnd/GasStand", false, []byte("8"))
	// A valid command after the invalid ones runs on the same queue, so once it is done all earlier ones were handled.
	h.send("9")
	if !h.wait(t) {
		t.Fatal("sentinel command failed")
	}
	want := []string{"GET", "POST:" + formType + ":zaehlerstand=9", "GET"}
	if got := h.guard.requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %v, want only the sentinel %v", got, want)
	}
	if n := len(h.pub.all()); n != 3 {
		t.Errorf("published %d messages, want 3", n)
	}
}

func TestNotAppliedNoAnswer(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "100", postAction: "ignore", postBody: "OK"}, "")
	h.send("200")
	if h.wait(t) {
		t.Fatal("command reported success")
	}
	if got := h.pub.all(); len(got) != 0 {
		t.Errorf("published %v, want nothing", got)
	}
}

// A lowering within apply_tolerance that the device ignored must not look applied.
func TestIgnoredLoweringWithinToleranceNoAnswer(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "102", postAction: "ignore", postBody: "OK"}, "")
	h.send("100")
	if h.wait(t) {
		t.Fatal("command reported success")
	}
	if got := h.pub.all(); len(got) != 0 {
		t.Errorf("published %v, want nothing", got)
	}
}

func TestPostFailuresNotRetried(t *testing.T) {
	cases := map[string]*fakeGuard{
		"status 500":     {reading: "1", postStatus: 500, postBody: "OK"},
		"body not OK":    {reading: "1", postBody: "ERR"},
		"connection cut": {reading: "1", postAction: "hangup"},
		"redirect":       {reading: "1", postAction: "redirect"},
	}
	for name, guard := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, guard, "")
			h.send("2")
			if h.wait(t) {
				t.Fatal("command reported success")
			}
			want := []string{"GET", "POST:" + formType + ":zaehlerstand=2"}
			if got := h.guard.requests(); !reflect.DeepEqual(got, want) {
				t.Errorf("requests = %v, want %v", got, want)
			}
			if got := h.pub.all(); len(got) != 0 {
				t.Errorf("published %v, want nothing", got)
			}
		})
	}
}

func TestGetRetried(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "1", getFailures: 2}, "")
	h.send("2")
	if !h.wait(t) {
		t.Fatal("command failed")
	}
	want := []string{"GET", "GET", "GET", "POST:" + formType + ":zaehlerstand=2", "GET"}
	if got := h.guard.requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestGetGivesUpWithoutPost(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "1", getFailures: 3}, "")
	h.send("2")
	if h.wait(t) {
		t.Fatal("command reported success")
	}
	if got := h.guard.requests(); !reflect.DeepEqual(got, []string{"GET", "GET", "GET"}) {
		t.Errorf("requests = %v", got)
	}
}

func TestPostBodyFormatting(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"100349.8", "100349.8"},
		{"0.001", "0.001"},
		{"12345678", "12345678"},
		{"1e3", "1000"},
		{"99999999", "99999999"},
		{"0.0000001", "0"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			h := newHarness(t, &fakeGuard{reading: "0"}, "")
			h.send(tc.in)
			h.wait(t)
			want := "POST:" + formType + ":zaehlerstand=" + tc.want
			if got := h.guard.requests(); len(got) < 2 || got[1] != want {
				t.Errorf("requests = %v, want %q", got, want)
			}
		})
	}
}

func TestDivisor(t *testing.T) {
	for _, tc := range []struct {
		cms  string
		want string
	}{
		{"0.1", `,"TeilerAlt":10,"TeilerNeu":10}`},
		{"0.01", `,"TeilerAlt":100,"TeilerNeu":100}`},
		{"0.3", `,"TeilerAlt":3,"TeilerNeu":3}`},
		{"0", `"StandNeu":2}`},
		{"-0.1", `"StandNeu":2}`},
		{"", `"StandNeu":2}`},
		{`"x"`, `"StandNeu":2}`},
	} {
		t.Run(tc.cms, func(t *testing.T) {
			h := newHarness(t, &fakeGuard{reading: "1", cms: tc.cms}, "")
			h.send("2")
			if !h.wait(t) {
				t.Fatal("command failed")
			}
			msgs := h.pub.all()
			if len(msgs) != 3 || !strings.HasSuffix(msgs[1].payload, tc.want) {
				t.Errorf("KORREKTUR = %v, want suffix %s", msgs, tc.want)
			}
		})
	}
}

// The MQTT router delivers messages one after another; the second command must start after the first and keep its order.
func TestCommandsRunInOrderWithoutOverlap(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "1", delay: 20 * time.Millisecond}, "")
	h.send("100")
	h.send("200")
	h.wait(t)
	h.wait(t)
	if h.guard.overlap.Load() {
		t.Error("requests to the device overlapped")
	}
	want := []string{
		"GET", "POST:" + formType + ":zaehlerstand=100", "GET",
		"GET", "POST:" + formType + ":zaehlerstand=200", "GET",
	}
	if got := h.guard.requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestConcurrentCommandsAreSerialized(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "1", delay: 10 * time.Millisecond}, "")
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.send(fmt.Sprint(10 + i))
		}()
	}
	wg.Wait()
	for range 5 {
		h.wait(t)
	}
	if h.guard.overlap.Load() {
		t.Error("requests to the device overlapped")
	}
	reqs := h.guard.requests()
	if len(reqs) != 15 {
		t.Fatalf("requests = %v", reqs)
	}
	for i := 0; i < 15; i += 3 {
		if reqs[i] != "GET" || !strings.HasPrefix(reqs[i+1], "POST:") || reqs[i+2] != "GET" {
			t.Fatalf("commands interleaved: %v", reqs)
		}
	}
}

func TestTooOldCommandNotPosted(t *testing.T) {
	const pw = "pw"
	h := newHarness(t, &fakeGuard{reading: "1", pwAnswer: "OK", getDelay: 100 * time.Millisecond}, pw)
	h.bridge.settings.MaxCommandAge = 50 * time.Millisecond
	h.send("2")
	if h.wait(t) {
		t.Fatal("command reported success")
	}
	want := []string{"GET", "PW:text/plain;charset=UTF-8:" + pw}
	if got := h.guard.requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	if got := h.pub.all(); len(got) != 0 {
		t.Errorf("published %v, want nothing", got)
	}
	if !strings.Contains(h.logs.String(), "drop command, too old") {
		t.Error("missing warning")
	}
}

// The command age counts from receipt, so a command that waited in the queue behind a slow one is dropped too.
func TestQueuedCommandAgesWhileWaiting(t *testing.T) {
	h := newHarness(t, &fakeGuard{reading: "1", delay: 40 * time.Millisecond}, "")
	h.bridge.settings.MaxCommandAge = 100 * time.Millisecond
	h.send("2")
	h.send("3")
	if !h.wait(t) {
		t.Fatal("first command failed")
	}
	if h.wait(t) {
		t.Fatal("second command reported success")
	}
	want := []string{"GET", "POST:" + formType + ":zaehlerstand=2", "GET", "GET"}
	if got := h.guard.requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestReadingStoredAtPulseResolution(t *testing.T) {
	for _, tc := range []struct {
		stored string
		want   bool
	}{{"100349.8", true}, {"100349.7", false}} {
		t.Run(tc.stored, func(t *testing.T) {
			h := newHarness(t, &fakeGuard{reading: "100000", cms: "0.1", storeAs: tc.stored}, "")
			h.send("100349.85")
			if got := h.wait(t); got != tc.want {
				t.Fatalf("confirmed = %v, want %v", got, tc.want)
			}
			if got := len(h.pub.all()); (got == 3) != tc.want {
				t.Errorf("published %d messages", got)
			}
		})
	}
}
