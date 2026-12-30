package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// This file reads the numbers the load and soak tests watch from /proc: the test process's open
// descriptors and resident memory, and the processes it started (the script runners and anything
// they started in turn). The load tests are Linux-only for that reason.

// childProc is one descendant of the test process.
type childProc struct {
	pid      int
	rssBytes int64
}

// descendants returns every live process that descends from the test process.
func descendants() []childProc {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	parent := map[int]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if ppid, ok := parentOf(pid); ok {
			parent[pid] = ppid
		}
	}
	self := os.Getpid()
	var found []childProc
	for pid := range parent {
		if descendsFrom(pid, self, parent) {
			found = append(found, childProc{pid: pid, rssBytes: residentBytes(strconv.Itoa(pid))})
		}
	}
	return found
}

// descendsFrom reports whether pid has ancestor among its parents. The walk is bounded by the
// number of processes, so a parent cycle in a half-read snapshot cannot loop.
func descendsFrom(pid, ancestor int, parent map[int]int) bool {
	for range len(parent) {
		next, ok := parent[pid]
		if !ok || next == 0 {
			return false
		}
		if next == ancestor {
			return true
		}
		pid = next
	}
	return false
}

// parentOf reads the parent process id from /proc/<pid>/stat. The command name is in parentheses
// and may hold spaces and parentheses itself, so the fields are counted from the last ")".
func parentOf(pid int) (int, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false // the process ended between listing and reading
	}
	text := string(data)
	_, rest, found := strings.Cut(text[strings.LastIndex(text, ")")+1:], " ")
	if !found {
		return 0, false
	}
	fields := strings.Fields(rest) // state, then ppid
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	return ppid, err == nil
}

// residentBytes returns the resident memory of /proc/<id>, which is "self" or a process id, or 0
// when it cannot be read.
func residentBytes(id string) int64 {
	data, err := os.ReadFile("/proc/" + id + "/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return pages * int64(os.Getpagesize())
}

// openDescriptors counts the test process's open file descriptors.
func openDescriptors() int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(entries) - 1 // ReadDir holds one descriptor of its own while it lists
}

// childrenCPUSeconds returns the processor time of every child the test process has waited for.
func childrenCPUSeconds() float64 {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &usage); err != nil {
		return 0
	}
	return timevalSeconds(usage.Utime) + timevalSeconds(usage.Stime)
}

func timevalSeconds(tv syscall.Timeval) float64 {
	return float64(tv.Sec) + float64(tv.Usec)/1e6
}
