// Command saddle-fake is the fake agent CLI that tests run turns on.
package main

import (
	"os"

	"github.com/brandonapol/saddle/v2/internal/driver/fake"
)

func main() { os.Exit(fake.Main(os.Args[1:], os.Stdout)) }
