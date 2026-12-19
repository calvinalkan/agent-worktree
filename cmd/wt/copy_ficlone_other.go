//go:build !(linux && (amd64 || arm64))

package main

func tryFiclone(_, _ uintptr) bool {
	return false
}

func probeReflinkSupport(_, _ string) bool {
	return false
}
