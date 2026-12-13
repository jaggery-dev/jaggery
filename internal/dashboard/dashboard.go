// Package dashboard is the embedded web UI an agent serves at jaggery.local.
// It is a single static page that polls the agent for the house snapshot and
// draws a card per machine; keeping it dependency-free (no build step) is what
// lets the agent stay one static binary.
package dashboard

import (
	"bytes"
	_ "embed"
	"html/template"
)

//go:embed index.html
var indexHTML []byte

// Index returns the dashboard page.
func Index() []byte { return indexHTML }

//go:embed trust.html
var trustHTML string

var trustPage = template.Must(template.New("trust").Parse(trustHTML))

// Trust is the page that offers the house root to a device: its fingerprint
// and how to trust it on each platform. An empty fingerprint means the house
// has no root yet.
func Trust(fingerprint string, generation int) []byte {
	var b bytes.Buffer
	_ = trustPage.Execute(&b, struct {
		Fingerprint string
		Generation  int
	}{fingerprint, generation})
	return b.Bytes()
}
