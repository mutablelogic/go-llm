//go:build !linux && !windows && !(darwin && cgo)

package cmd

// canWatch is whether go-filer's directory backend watches here
const canWatch = false
