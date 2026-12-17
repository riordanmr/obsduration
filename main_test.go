package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestOptions(t *testing.T) {
	opts, err := parseOptions([]string{"-n", "OBS"})
	if err != nil || opts.name != "OBS" || opts.percent != 25 || opts.interval != 5*time.Second || opts.allNames || len(opts.ignored) != 0 {
		t.Fatalf("defaults: %+v, %v", opts, err)
	}
	opts, err = parseOptions([]string{"-n", "OBS", "-p", "0", "-s", "0.5"})
	if err != nil || opts.percent != 0 || opts.interval != 500*time.Millisecond || opts.allNames || len(opts.ignored) != 0 {
		t.Fatalf("explicit options: %+v, %v", opts, err)
	}
	opts, err = parseOptions([]string{})
	if err != nil || opts.name != "" || opts.percent != 25 || opts.interval != 5*time.Second || !opts.allNames || len(opts.ignored) != 0 {
		t.Fatalf("no -n option: %+v, %v", opts, err)
	}
	opts, err = parseOptions([]string{"-g", "ignore1,ignore2"})
	if err != nil || len(opts.ignored) != 2 || !opts.ignored["ignore1"] || !opts.ignored["ignore2"] {
		t.Fatalf("ignore list: %+v, %v", opts, err)
	}
	opts, err = parseOptions([]string{"-g", ""})
	if err != nil || len(opts.ignored) != 0 {
		t.Fatalf("empty ignore list: %+v, %v", opts, err)
	}
	opts, err = parseOptions([]string{"-g", "ignore1, ignore2 , ignore3"})
	if err != nil || len(opts.ignored) != 3 || !opts.ignored["ignore1"] || !opts.ignored["ignore2"] || !opts.ignored["ignore3"] {
		t.Fatalf("ignore list with spaces: %+v, %v", opts, err)
	}
	for _, args := range [][]string{
		{"-n", ""}, {"-n", " "}, {"-n", "OBS", "-p", "-1"},
		{"-n", "OBS", "-p", "101"}, {"-n", "OBS", "-p", "NaN"},
		{"-n", "OBS", "-s", "0"}, {"-n", "OBS", "-s", "Inf"},
		{"-n", "OBS", "-s", "0.0000000001"}, {"-n", "OBS", "extra"},
		{"-n", "OBS", "-unknown"},
	} {
		if _, err := parseOptions(args); err == nil {
			t.Errorf("accepted invalid arguments %q", args)
		}
	}
}

func TestParseRegistry(t *testing.T) {
	data := []byte(`<?xml version="1.0"?><plist><array>
		<dict><key>IORegistryEntryID</key><integer>42</integer>
		<key>IOUserClientCreator</key><string>pid 123, My App</string>
		<key>AppUsage</key><array>
			<dict><key>accumulatedGPUTime</key><integer>100</integer></dict>
			<dict><key>accumulatedGPUTime</key><integer>200</integer></dict>
		</array></dict>
	</array></plist>`)
	got, err := parseRegistry(data)
	if err != nil {
		t.Fatal(err)
	}
	if got[42] != (client{123, "My App", 300}) || len(got) != 1 {
		t.Fatalf("unexpected clients: %+v", got)
	}
	for _, invalid := range []string{
		"", "<plist><dict/></plist>",
		strings.Replace(string(data), "<integer>42</integer>", "<string>42</string>", 1),
		strings.Replace(string(data), "pid 123, My App", "invalid", 1),
		strings.Replace(string(data), "<integer>100</integer>", "<integer>-1</integer>", 1),
	} {
		if _, err := parseRegistry([]byte(invalid)); err == nil {
			t.Errorf("accepted invalid registry data: %s", invalid)
		}
	}
}

func TestProcessNames(t *testing.T) {
	names, err := parseProcessNames("  123 /Applications/My App.app/Contents/MacOS/My App\n  456 /usr/bin/NotificationCenter\n")
	if err != nil || names[123] != "My App" || names[456] != "NotificationCenter" {
		t.Fatalf("process names: %v, %v", names, err)
	}
	if _, err := parseProcessNames("not-a-pid /bin/test"); err == nil {
		t.Fatal("accepted invalid ps output")
	}
}

func TestTransitions(t *testing.T) {
	m := monitor{name: "OBS", threshold: 25, allNames: false, ignored: make(map[string]bool), active: make(map[int]time.Time), hadActiveBefore: false}
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var out bytes.Buffer
	observe := func(offset time.Duration, clients map[uint64]client) {
		t.Helper()
		if err := m.observe(start.Add(offset), clients, &out); err != nil {
			t.Fatal(err)
		}
	}
	observe(0, map[uint64]client{1: {10, "OBS", 1e9}})
	observe(time.Second, map[uint64]client{1: {10, "OBS", 1250000000}})
	if out.Len() != 0 {
		t.Fatalf("equal threshold should not start: %s", out.String())
	}
	observe(2*time.Second, map[uint64]client{1: {10, "OBS", 1750000000}, 2: {11, "OBS", 500000000}})
	if got := strings.Count(out.String(), "started"); got != 2 {
		t.Fatalf("expected two starts, got %d: %s", got, out.String())
	}
	observe(3*time.Second+234*time.Millisecond, map[uint64]client{1: {10, "OBS", 1750000000}})
	got := out.String()
	if !strings.Contains(got, "pid 10) GPU 0.00%: stopped; duration 0:00:01.23") ||
		!strings.Contains(got, "pid 11) GPU 0.00%: stopped; duration 0:00:01.23") {
		t.Fatalf("missing stops: %s", got)
	}
}

func TestCounterDecreaseAndDuration(t *testing.T) {
	m := monitor{name: "OBS", threshold: 25, allNames: false, ignored: make(map[string]bool), active: make(map[int]time.Time), hadActiveBefore: false}
	var out bytes.Buffer
	now := time.Now()
	if err := m.observe(now, map[uint64]client{1: {1, "OBS", 5e9}}, &out); err != nil {
		t.Fatal(err)
	}
	if err := m.observe(now.Add(time.Second), map[uint64]client{1: {1, "OBS", 1e9}}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("counter decrease caused a false start: %s", out.String())
	}
	if got := formatDuration(25*time.Hour + 2*time.Minute + 3*time.Second + 456*time.Millisecond); got != "25:02:03.45" {
		t.Fatalf("duration = %s", got)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("write failed") }

func TestOutputError(t *testing.T) {
	m := monitor{name: "OBS", threshold: 25, allNames: false, ignored: make(map[string]bool), active: make(map[int]time.Time), hadActiveBefore: false}
	now := time.Now()
	if err := m.observe(now, map[uint64]client{1: {1, "OBS", 0}}, failingWriter{}); err != nil {
		t.Fatal(err)
	}
	if err := m.observe(now.Add(time.Second), map[uint64]client{1: {1, "OBS", 1e9}}, failingWriter{}); err == nil {
		t.Fatal("expected write error")
	}
}

func TestAllNames(t *testing.T) {
	m := monitor{name: "", threshold: 25, allNames: true, ignored: make(map[string]bool), active: make(map[int]time.Time), hadActiveBefore: false}
	var out bytes.Buffer
	now := time.Now()
	if err := m.observe(now, map[uint64]client{1: {10, "OBS", 1e9}, 2: {11, "Safari", 2e9}}, &out); err != nil {
		t.Fatal(err)
	}
	if err := m.observe(now.Add(time.Second), map[uint64]client{1: {10, "OBS", 1300000000}, 2: {11, "Safari", 3e9}}, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "OBS (pid 10) GPU 30.00%: started") ||
		!strings.Contains(got, "Safari (pid 11) GPU 100.00%: started") {
		t.Fatalf("expected both processes to start, got: %s", got)
	}
}

func TestBeepOnAllStop(t *testing.T) {
	m := monitor{name: "OBS", threshold: 25, allNames: false, ignored: make(map[string]bool), active: make(map[int]time.Time), hadActiveBefore: false}
	var out bytes.Buffer
	now := time.Now()
	
	// First observe: establish baseline (no output yet)
	if err := m.observe(now, map[uint64]client{1: {10, "OBS", 1e9}}, &out); err != nil {
		t.Fatal(err)
	}
	
	// Second observe: process starts (goes above threshold)
	if err := m.observe(now.Add(time.Second), map[uint64]client{1: {10, "OBS", 1300000000}}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "started") {
		t.Fatalf("expected start message, got: %s", out.String())
	}
	
	// Third observe: process stops (goes below threshold) - should trigger beep
	out.Reset()
	if err := m.observe(now.Add(2*time.Second), map[uint64]client{1: {10, "OBS", 1300000000}}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "stopped") {
		t.Fatalf("expected stop message, got: %s", out.String())
	}
}

func TestIgnoreList(t *testing.T) {
	ignoredProcs := map[string]bool{"Safari": true, "Chrome": true}
	m := monitor{name: "", threshold: 25, allNames: true, ignored: ignoredProcs, active: make(map[int]time.Time), hadActiveBefore: false}
	var out bytes.Buffer
	now := time.Now()
	
	// First observe: establish baseline with one ignored and one monitored process
	if err := m.observe(now, map[uint64]client{
		1: {10, "Safari", 1e9},      // ignored
		2: {11, "OBS", 1e9},          // monitored
	}, &out); err != nil {
		t.Fatal(err)
	}
	
	// Second observe: Safari exceeds threshold (should be ignored), OBS exceeds threshold (should be reported)
	if err := m.observe(now.Add(time.Second), map[uint64]client{
		1: {10, "Safari", 1300000000}, // ignored
		2: {11, "OBS", 1300000000},    // monitored
	}, &out); err != nil {
		t.Fatal(err)
	}
	
	got := out.String()
	if strings.Contains(got, "Safari") {
		t.Fatalf("Safari should be ignored, got: %s", got)
	}
	if !strings.Contains(got, "OBS") {
		t.Fatalf("OBS should be monitored, got: %s", got)
	}
}

