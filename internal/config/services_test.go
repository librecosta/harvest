package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const workerYAML = `name: fixture-worker
center:
  url: "http://127.0.0.1:8080"
  token: "worker_test_only_0123456789abcdefgh"
concurrency: 1
`

const directWorker = workerYAML + `egress:
  profiles:
    - name: direct-cn
      mode: direct
      direct_region: cn
`

const workerEgress = `egress:
  profiles:
    - name: regional
      mode: require_proxy
      endpoints: [exit]
  endpoints:
    - id: exit
      url: "socks5://fixture:testsecret@127.0.0.1:1080"
      enabled: true
      region: cn
      concurrency: 2
      health_target: "127.0.0.1:1080"
      cooldown_seconds: 10
      bytes_per_minute: 131072
`

func TestWorkerYAMLIsIndependentAndStrict(t *testing.T) {
	for _, test := range []struct {
		name, yaml string
		valid      bool
	}{
		{"worker", directWorker, true},
		{"Docker DNS", strings.Replace(directWorker, "127.0.0.1", "harvest", 1), true},
		{"explicit HTTPS", strings.Replace(directWorker, "http://127.0.0.1", "https://harvest.example.invalid", 1), true},
		{"empty control port", strings.Replace(directWorker, "127.0.0.1:8080", "harvest:", 1), false},
		{"invalid control port", strings.Replace(directWorker, ":8080", ":65536", 1), false},
		{"public DNS HTTP", strings.Replace(directWorker, "127.0.0.1", "harvest.example.invalid", 1), false},
		{"server fields", directWorker + "database: {password: secret}\n", false},
		{"obsolete Offers", directWorker + "offers: [{capability: test.run}]\n", false},
		{"plain public URL", strings.Replace(directWorker, "127.0.0.1", "8.8.8.8", 1), false},
		{"URL credentials", strings.Replace(directWorker, "127.0.0.1", "user:secret@127.0.0.1", 1), false},
		{"duplicate key", directWorker + "concurrency: 2\n", false},
		{"configured proxy", workerYAML + workerEgress, true},
		{"remote DNS scheme", workerYAML + strings.Replace(workerEgress, "socks5://", "socks5h://", 1), false},
		{"out of range port", workerYAML + strings.Replace(workerEgress, ":1080", ":70000", 1), false},
		{"credentials without password", workerYAML + strings.Replace(workerEgress, "fixture:testsecret", "fixture", 1), false},
		{"wrong health target", workerYAML + strings.Replace(workerEgress, "health_target: \"127.0.0.1:1080\"", "health_target: \"127.0.0.1:5555\"", 1), false},
		{"invalid fallback", workerYAML + strings.Replace(workerEgress, "mode: require_proxy", "mode: require_proxy\n      allow_direct: true", 1), false},
		{"unknown endpoint", workerYAML + strings.Replace(workerEgress, "[exit]", "[missing]", 1), false},
		{"fixture policy injection", workerYAML + workerEgress + "  fixture: true\n", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worker.yaml")
			if err := os.WriteFile(path, []byte(test.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadV2Worker(path)
			if (err == nil) != test.valid {
				t.Fatalf("unexpected validation result: %v", err)
			}
			if test.valid && (cfg.Name != "fixture-worker" || len(cfg.Egress.Profiles) != 1) {
				t.Fatal("worker identity or egress profile was not decoded")
			}
		})
	}
}
