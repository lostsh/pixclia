package main

import (
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
)

// Profiling hooks for performance work, off unless the environment asks:
//
//	PIXCLIA_CPUPROFILE=cpu.prof pixclia edit ...   # go tool pprof cpu.prof
//	PIXCLIA_MEMPROFILE=mem.prof pixclia edit ...   # allocation profile at exit
//
// They are deliberately not command-line flags: the CLI surface is a
// stable contract for agents.
func startProfiling() (stop func()) {
	var stops []func()
	if path := os.Getenv("PIXCLIA_CPUPROFILE"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pixclia: cpu profile:", err)
		} else if err := pprof.StartCPUProfile(f); err != nil {
			fmt.Fprintln(os.Stderr, "pixclia: cpu profile:", err)
			f.Close()
		} else {
			stops = append(stops, func() { pprof.StopCPUProfile(); f.Close() })
		}
	}
	if path := os.Getenv("PIXCLIA_MEMPROFILE"); path != "" {
		runtime.MemProfileRate = 64 << 10
		stops = append(stops, func() {
			f, err := os.Create(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, "pixclia: mem profile:", err)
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
