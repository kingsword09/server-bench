//go:build !darwin && !linux

package main

func processCPUSeconds() *float64 { return nil }
