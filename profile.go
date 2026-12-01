package main

import (
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
)

// Profiling hooks for performance work, off unless the environment asks:
//
//	RAWROOM_CPUPROFILE=cpu.prof rawroom edit ...   # go tool pprof cpu.prof
//	RAWROOM_MEMPROFILE=mem.prof rawroom edit ...   # allocation profile at exit
//
// They are deliberately not command-line flags: the CLI surface is a
// stable contract for agents.
func startProfiling() (stop func()) {
	var stops []func()
	if path := os.Getenv("RAWROOM_CPUPROFILE"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "rawroom: cpu profile:", err)
		} else if err := pprof.StartCPUProfile(f); err != nil {
			fmt.Fprintln(os.Stderr, "rawroom: cpu profile:", err)
			f.Close()
		} else {
			stops = append(stops, func() { pprof.StopCPUProfile(); f.Close() })
		}
	}
	if path := os.Getenv("RAWROOM_MEMPROFILE"); path != "" {
		runtime.MemProfileRate = 64 << 10
		stops = append(stops, func() {
			f, err := os.Create(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, "rawroom: mem profile:", err)
				return
			}
			defer f.Close()
			_ = pprof.Lookup("allocs").WriteTo(f, 0)
		})
	}
	return func() {
		for _, s := range stops {
			s()
		}
	}
}
