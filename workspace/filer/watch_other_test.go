//go:build !linux && !windows && !(darwin && cgo)

package filer_test

// canWatch is whether go-filer's directory backend watches here
const canWatch = false
