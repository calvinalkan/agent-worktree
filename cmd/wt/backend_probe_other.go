//go:build !linux

package main

func isZFSDatasetMountpoint(_ string) bool {
	return false
}

func probeReflinkSupport(_, _, _ string) bool {
	return false
}
