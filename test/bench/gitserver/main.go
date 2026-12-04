// Command gitserver serves the bare Git repositories in a directory over
// Git's smart HTTP protocol by running git http-backend, which refuses
// anonymous pushes. The benchmark uses it so that an Argo CD inside a local
// cluster can clone the generated fixture without the fixture being pushed
// anywhere.
package main

import (
	"flag"
	"log"
	"net/http"
	"net/http/cgi" //nolint:gosec // Httpoxy is fixed in every Go release this module builds with
	"os/exec"
	"path/filepath"
	"time"
)

func main() {
	listen := flag.String("listen", ":8080", "address to listen on")
	root := flag.String("root", ".", "directory holding the bare repositories, as <name>.git")
	flag.Parse()

	git, err := exec.LookPath("git")
	if err != nil {
		log.Fatal(err)
	}
	projectRoot, err := filepath.Abs(*root)
	if err != nil {
		log.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: git,
		Args: []string{"http-backend"},
		Env: []string{
			"GIT_PROJECT_ROOT=" + projectRoot,
			"GIT_HTTP_EXPORT_ALL=1",
			// Argo CD fetches a commit by its hash when the branch it
			// resolved isn't in its clone yet.
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=uploadpack.allowAnySHA1InWant",
			"GIT_CONFIG_VALUE_0=true",
		},
	}
	server := &http.Server{
		Addr:              *listen,
		Handler:           backend,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("serving %s on %s", projectRoot, *listen)
	log.Fatal(server.ListenAndServe())
}
