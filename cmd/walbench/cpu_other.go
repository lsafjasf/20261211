//go:build !linux

package main

func rusageCPUSeconds() float64 { return 0 }

type cpuSampler struct{}

func startCPUSampler() *cpuSampler { return &cpuSampler{} }

func (s *cpuSampler) stopAndMax() float64 { return 0 }
