//go:build darwin || linux

package main

import "syscall"

func processCPUSeconds() *float64 {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return nil
	}
	seconds := float64(usage.Utime.Nano()+usage.Stime.Nano()) / 1e9
	return &seconds
}
