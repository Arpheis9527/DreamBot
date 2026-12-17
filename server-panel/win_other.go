//go:build !windows

package main

import (
	"fmt"
	"os"
)

func panelFocusExisting(title string) bool { return false }

func panelMessageBox(title, text string) {
	fmt.Fprintf(os.Stderr, "\n[%s]\n%s\n", title, text)
}
