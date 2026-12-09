package diff

import (
	"fmt"
	"path"
	"testing"
)

// BenchmarkCompare times the comparison of two rendered trees with a given
// number of Applications of three manifests each, where head changes one
// Application in ten.
func BenchmarkCompare(b *testing.B) {
	for _, count := range []int{100, 1000} {
		b.Run(fmt.Sprintf("applications=%d", count), func(b *testing.B) {
			base, head := b.TempDir(), b.TempDir()
			writeTree(b, base, renderedTree(count, false))
			writeTree(b, head, renderedTree(count, true))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Compare(base, head, DefaultOptions()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// renderedTree returns the files of a rendered tree with count
// Applications, each with a Deployment, a Service and a ConfigMap, in the
// layout that "argocd-diff hydrate" writes. When changed is set, one
// Application in ten has a new image tag and a new ConfigMap value.
func renderedTree(count int, changed bool) map[string]string {
	files := make(map[string]string, count*3)
	for i := range count {
		tag, level := "1.0.0", "info"
		if changed && i%10 == 0 {
			tag, level = "1.1.0", "debug"
		}
		dir := fmt.Sprintf("app-%d/app-%d", i, i)
		files[path.Join(dir, "Deployment", "web.yaml")] = fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: app-%d
  labels:
    app.kubernetes.io/name: web
    app.kubernetes.io/version: %q
spec:
  replicas: 2
  selector:
    matchLabels:
      app.kubernetes.io/name: web
  template:
    metadata:
      labels:
        app.kubernetes.io/name: web
    spec:
      containers:
        - name: web
          image: example/web:%s
          ports:
            - containerPort: 8080
          resources:
            requests:
              cpu: 100m
              memory: 128Mi
`, i, tag, tag)
		files[path.Join(dir, "Service", "web.yaml")] = fmt.Sprintf(`apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: app-%d
spec:
  selector:
    app.kubernetes.io/name: web
  ports:
    - port: 80
      targetPort: 8080
`, i)
		files[path.Join(dir, "ConfigMap", "web.yaml")] = fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: web
  namespace: app-%d
data:
  LOG_LEVEL: %s
  INSTANCE: app-%d
`, i, level, i)
	}
	return files
}
