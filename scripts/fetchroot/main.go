// fetchroot prints Sigstore's current public-good trusted root (TUF), for
// scripts/refresh-trust-root.sh. Run by hand only.
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sigstore/sigstore-go/pkg/root"
)

func main() {
	tr, err := root.FetchTrustedRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	b, err := json.Marshal(tr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Stdout.Write(b)
}
