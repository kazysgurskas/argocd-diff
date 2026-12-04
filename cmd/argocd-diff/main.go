// Command argocd-diff renders the ArgoCD Applications of two checkouts of a
// GitOps repository and reports how the manifests they produce differ.
package main

import (
	"fmt"
	"os"

	"github.com/kazysgurskas/argocd-diff/internal/cmd"
)

func main() {
	if err := cmd.New().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "argocd-diff:", err)
		os.Exit(1)
	}
}
