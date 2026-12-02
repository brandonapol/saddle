//go:build race

package soak

func init() { raceDetector = true }
