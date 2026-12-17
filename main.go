// obsduration is a MacOS utility that monitors GPU usage of processes.
// When a process makes heavy use of the GPU but then stops doing so,
// obsduration notifies the user.
// The purpose is to alert the user when a long-running image generation process
// is complete.
//
// Mark Riordan and GitHub Copilot, December 2026.

package main

import (
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const usage = "Usage: obsduration [-n name] [-p percent] [-s seconds] [-g ignoreList]\n"

type options struct {
	name     string
	percent  float64
	interval time.Duration
	allNames bool
	ignored  map[string]bool
}

func parseOptions(args []string) (options, error) {
	flags := flag.NewFlagSet("obsduration", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	name := flags.String("n", "", "process name")
	percent := flags.Float64("p", 25, "GPU percentage")
	seconds := flags.Float64("s", 5, "poll interval in seconds")
	ignoreList := flags.String("g", "", "comma-separated list of process names to ignore")
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() != 0 ||
		math.IsNaN(*percent) || math.IsInf(*percent, 0) || *percent < 0 || *percent > 100 ||
		math.IsNaN(*seconds) || math.IsInf(*seconds, 0) || *seconds < 1e-9 ||
		*seconds >= float64(math.MaxInt64)/float64(time.Second) {
		return options{}, errors.New("invalid arguments")
	}

	var allNames bool
	nameProvided := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "n" {
			nameProvided = true
		}
	})

	trimmedName := strings.TrimSpace(*name)
	if nameProvided && trimmedName == "" {
		return options{}, errors.New("invalid arguments")
	}
	allNames = !nameProvided

	ignored := make(map[string]bool)
	if *ignoreList != "" {
		for _, proc := range strings.Split(*ignoreList, ",") {
			trimmed := strings.TrimSpace(proc)
			if trimmed != "" {
				ignored[trimmed] = true
			}
		}
	}

	return options{trimmedName, *percent, time.Duration(*seconds * float64(time.Second)), allNames, ignored}, nil
}

// node is the subset of XML plist structure needed to read the registry.
type node struct {
	XMLName  xml.Name
	Text     string `xml:",chardata"`
	Children []node `xml:",any"`
}

func dictionary(n node) (map[string]node, error) {
	if n.XMLName.Local != "dict" || len(n.Children)%2 != 0 {
		return nil, errors.New("invalid plist dictionary")
	}
	result := make(map[string]node, len(n.Children)/2)
	for i := 0; i < len(n.Children); i += 2 {
		key := n.Children[i]
		if key.XMLName.Local != "key" {
			return nil, errors.New("invalid plist dictionary key")
		}
		if _, exists := result[key.Text]; exists {
			return nil, fmt.Errorf("duplicate plist key %q", key.Text)
		}
		result[key.Text] = n.Children[i+1]
	}
	return result, nil
}

func integer(n node) (uint64, error) {
	if n.XMLName.Local != "integer" {
		return 0, errors.New("expected plist integer")
	}
	return strconv.ParseUint(strings.TrimSpace(n.Text), 10, 64)
}

type client struct {
	pid     int
	name    string
	gpuTime uint64
}

func parseRegistry(data []byte) (map[uint64]client, error) {
	var root node
	if err := xml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode registry plist: %w", err)
	}
	if root.XMLName.Local != "plist" || len(root.Children) != 1 || root.Children[0].XMLName.Local != "array" {
		return nil, errors.New("unexpected registry plist structure")
	}
	clients := make(map[uint64]client)
	for _, entry := range root.Children[0].Children {
		props, err := dictionary(entry)
		if err != nil {
			return nil, err
		}
		creator, ok := props["IOUserClientCreator"]
		if !ok || creator.XMLName.Local != "string" {
			return nil, errors.New("GPU client missing creator")
		}
		pidText, name, ok := strings.Cut(strings.TrimPrefix(creator.Text, "pid "), ", ")
		if !strings.HasPrefix(creator.Text, "pid ") || !ok || name == "" {
			return nil, fmt.Errorf("invalid GPU client creator %q", creator.Text)
		}
		pid, err := strconv.Atoi(pidText)
		if err != nil || pid <= 0 {
			return nil, fmt.Errorf("invalid GPU client PID %q", pidText)
		}
		id, err := integer(props["IORegistryEntryID"])
		if err != nil {
			return nil, fmt.Errorf("invalid GPU client ID: %w", err)
		}
		if _, exists := clients[id]; exists {
			return nil, fmt.Errorf("duplicate GPU client ID %d", id)
		}
		usage, ok := props["AppUsage"]
		if !ok || usage.XMLName.Local != "array" {
			return nil, fmt.Errorf("GPU client %d missing AppUsage", id)
		}
		var total uint64
		for _, queue := range usage.Children {
			values, err := dictionary(queue)
			if err != nil {
				return nil, err
			}
			gpuTime, err := integer(values["accumulatedGPUTime"])
			if err != nil || math.MaxUint64-total < gpuTime {
				return nil, fmt.Errorf("invalid GPU time for client %d", id)
			}
			total += gpuTime
		}
		clients[id] = client{pid, name, total}
	}
	return clients, nil
}

func sample() (map[uint64]client, error) {
	cmd := exec.Command("/usr/sbin/ioreg", "-a", "-r", "-c", "IOGPUDeviceUserClient", "-d", "1")
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ioreg: %w", err)
	}
	if len(data) == 0 {
		return nil, errors.New("GPU client statistics unavailable")
	}
	clients, err := parseRegistry(data)
	if err != nil {
		return nil, err
	}
	data, err = exec.Command("/bin/ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	names, err := parseProcessNames(string(data))
	if err != nil {
		return nil, err
	}
	for id, c := range clients {
		name, ok := names[c.pid]
		if !ok {
			// The process exited between the registry and process snapshots.
			delete(clients, id)
			continue
		}
		c.name = name
		clients[id] = c
	}
	return clients, nil
}

func parseProcessNames(data string) (map[int]string, error) {
	names := make(map[int]string)
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		line = strings.TrimSpace(line)
		separator := strings.IndexAny(line, " \t")
		if separator < 0 {
			return nil, fmt.Errorf("invalid ps output: %q", line)
		}
		pid, err := strconv.Atoi(line[:separator])
		path := strings.TrimSpace(line[separator:])
		if err != nil || pid <= 0 || path == "" {
			return nil, fmt.Errorf("invalid ps output: %q", line)
		}
		names[pid] = filepath.Base(path)
	}
	return names, nil
}

type monitor struct {
	name            string
	threshold       float64
	allNames        bool
	ignored         map[string]bool
	previous        map[uint64]client
	last            time.Time
	active          map[int]time.Time
	hadActiveBefore bool
}

func (m *monitor) observe(now time.Time, current map[uint64]client, out io.Writer) error {
	if m.previous == nil {
		m.previous, m.last = current, now
		return nil
	}
	elapsed := now.Sub(m.last)
	if elapsed <= 0 {
		return errors.New("non-positive sampling interval")
	}
	totals := make(map[int]float64)
	pidToName := make(map[int]string)
	for id, c := range current {
		//fmt.Println(c.name)
		if m.ignored[c.name] {
			continue
		}
		if !m.allNames && c.name != m.name {
			continue
		}
		pidToName[c.pid] = c.name
		previous, found := m.previous[id]
		delta := c.gpuTime
		if found && previous.pid == c.pid && previous.name == c.name {
			if c.gpuTime < previous.gpuTime {
				// A queue disappeared; its prior counter cannot be recovered.
				delta = 0
			} else {
				delta -= previous.gpuTime
			}
		}
		totals[c.pid] += float64(delta)
	}
	for pid := range m.active {
		if _, ok := totals[pid]; !ok {
			totals[pid] = 0
		}
	}

	var anyAboveThreshold bool
	for pid, gpuTime := range totals {
		percent := gpuTime / float64(elapsed) * 100
		start, active := m.active[pid]
		stamp := now.Format("2006-01-02 15:04:05.00")
		processName := pidToName[pid]
		if percent > m.threshold && !active {
			if _, err := fmt.Fprintf(out, "%s %s (pid %d) GPU %.2f%%: started\n", stamp, processName, pid, percent); err != nil {
				return err
			}
			m.active[pid] = now
			anyAboveThreshold = true
		} else if percent <= m.threshold && active {
			if _, err := fmt.Fprintf(out, "%s %s (pid %d) GPU %.2f%%: stopped; duration %s\n", stamp, processName, pid, percent, formatDuration(now.Sub(start))); err != nil {
				return err
			}
			delete(m.active, pid)
		} else if active {
			anyAboveThreshold = true
		}
	}

	// Emit beep if no processes are above threshold and we had active processes
	if !anyAboveThreshold && len(m.active) == 0 && m.hadActiveBefore {
		if err := beep(); err != nil {
			// Log the error but don't fail
			fmt.Fprintf(os.Stderr, "obsduration: beep failed: %v\n", err)
		}
	}

	m.hadActiveBefore = anyAboveThreshold
	m.previous, m.last = current, now
	return nil
}

func formatDuration(d time.Duration) string {
	hundredths := d / (10 * time.Millisecond)
	return fmt.Sprintf("%d:%02d:%02d.%02d", hundredths/360000, hundredths/6000%60, hundredths/100%60, hundredths%100)
}

func beep() error {
	cmd := exec.Command("osascript", "-e", "beep")
	return cmd.Run()
}

func run(opts options, out io.Writer) error {
	fmt.Println("Running with options:", opts)
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return errors.New("Apple silicon macOS is required")
	}
	m := monitor{name: opts.name, threshold: opts.percent, allNames: opts.allNames, ignored: opts.ignored, active: make(map[int]time.Time)}
	for {
		clients, err := sample()
		if err != nil {
			return err
		}
		if err := m.observe(time.Now(), clients, out); err != nil {
			return err
		}
		time.Sleep(opts.interval)
	}
}

func main() {
	opts, err := parseOptions(os.Args[1:])
	if err != nil {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(1)
	}
	if err := run(opts, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "obsduration: %v\n", err)
		os.Exit(1)
	}
}
