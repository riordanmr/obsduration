# obsduration

`obsduration` logs when a process's GPU use crosses a threshold and how long
it remains above that threshold. It requires macOS on Apple silicon and Go
1.21 or later to build. No administrator privileges are required.

```sh
go build -o obsduration .
./obsduration -n OBS -p 25 -s 5
```

`-n` is optional; if specified, it must exactly match the executable's name
(case-sensitive), as shown by `ps -axo pid,comm` (use the final path component).
If not specified, all processes with GPU usage are monitored. Each matching
process is monitored separately by PID.
`-p` is a percentage from 0 to 100 (default 25); `-s` is a positive polling
interval in seconds (default 5), and may be fractional. Interrupt the program
with Ctrl-C to stop it.

GPU usage is the change in each process's accumulated GPU time divided by the
elapsed time between polls. The first poll establishes a baseline, so the first
result is available after one interval. A start is logged when usage is strictly
greater than the threshold; a stop is logged when it is at or below it, or
when the process's GPU clients disappear. Timestamps and durations describe
the observed poll times, not the exact moments of transition.

This uses Apple's undocumented I/O registry GPU client statistics, which may
change or be unavailable on other macOS versions or hardware. Processes without
a GPU client produce no readings. GPU time may exceed elapsed time when work
overlaps, so the reported percentage can exceed 100%. If a command queue is
destroyed between polls, its final GPU time is unavailable and that client's
usage may be underestimated for that interval. Monitoring errors are reported
on standard error and terminate the program with status 1.
