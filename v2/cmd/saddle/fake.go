//go:build fake

package main

import (
	"os"

	"github.com/brandonapol/saddle/v2/internal/driver"
	"github.com/brandonapol/saddle/v2/internal/driver/fake"
)

// A saddle2 built with -tags fake, for tests and the soak, runs turns on the
// fake CLI that SADDLE_FAKE_BIN names. A release build has no fake driver.
func init() {
	if d, ok := fake.FromEnv(os.Getenv); ok {
		driver.Register(d)
	}
}
