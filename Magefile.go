//go:build mage

package main

import (
	"fmt"
	"os"
	"os/exec"

	// mage:import
	build "github.com/grafana/grafana-plugin-sdk-go/build"
	"github.com/magefile/mage/mg"
)

// Hello prints a message (shows that you can define custom Mage targets).
func Hello() {
	fmt.Println("hello plugin developer!")
}

// Default configures the default target.
var Default = build.BuildAll

// Semantic holds the semantic-layer targets (docs/verbs-layer.md §10).
type Semantic mg.Namespace

// Generate regenerates semantic/generated/semconv.json from the pinned
// OpenTelemetry semantic-conventions release.
func (Semantic) Generate() error {
	cmd := exec.Command("go", "run", "./semantic/internal/gen")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
