// Tests for the motel CLI commands
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/andrewh/motel/pkg/semconv"
	"github.com/andrewh/motel/pkg/synth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func writeTestConfig(t *testing.T, content string) string {
	return writeTestFile(t, "config.yaml", content)
}

func writeTestFile(t *testing.T, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

const validConfig = `
version: 1
services:
  gateway:
    operations:
      GET /users:
        duration: 30ms +/- 10ms
        error_rate: 0.1%
        calls:
          - backend.list
  backend:
    operations:
      list:
        duration: 20ms +/- 5ms
        error_rate: 0.1%
traffic:
  rate: 100/s
`

func TestTracerSourceMissingProvider(t *testing.T) {
	t.Parallel()

	topo := &synth.Topology{Services: map[string]*synth.Service{
		"gateway": {Name: "gateway"},
	}}

	_, err := tracerSource(topo, map[string]*sdktrace.TracerProvider{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing tracer provider")
	assert.Contains(t, err.Error(), "gateway")
}

func TestTracerSourceReturnsTracer(t *testing.T) {
	t.Parallel()

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
	topo := &synth.Topology{Services: map[string]*synth.Service{
		"gateway": {Name: "gateway"},
	}}

	tracers, err := tracerSource(topo, map[string]*sdktrace.TracerProvider{"gateway": tp})
	require.NoError(t, err)
	assert.NotNil(t, tracers("gateway"))
}

func TestValidateCommand(t *testing.T) {
	t.Parallel()

	t.Run("valid config", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)

		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "Configuration valid")
		assert.Contains(t, out.String(), "2 services")
		assert.Contains(t, out.String(), "1 root operation\n")
	})

	t.Run("plural root operations", func(t *testing.T) {
		t.Parallel()
		cfg := `
version: 1
services:
  svc-a:
    operations:
      op-a:
        duration: 10ms
  svc-b:
    operations:
      op-b:
        duration: 10ms
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "2 services")
		assert.Contains(t, out.String(), "2 root operations")
	})

	t.Run("singular service", func(t *testing.T) {
		t.Parallel()
		cfg := `
version: 1
services:
  svc:
    operations:
      op:
        duration: 10ms
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "1 service,")
	})

	t.Run("invalid config", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, `
version: 1
services:
  svc:
    operations:
      op:
        duration: not-a-duration
traffic:
  rate: 100/s
`)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duration")
	})

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"validate", "/nonexistent/config.yaml"})

		err := root.Execute()
		require.Error(t, err)
	})
}

func TestVersionCommand(t *testing.T) {
	t.Parallel()

	root := rootCmd()
	root.SetArgs([]string{"version"})

	var out bytes.Buffer
	root.SetOut(&out)

	err := root.Execute()
	require.NoError(t, err)
}

func TestRunCommand(t *testing.T) {
	t.Parallel()

	t.Run("with stdout and short duration", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)

		root := rootCmd()
		root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", path})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("missing config file", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"run", "--stdout", "/nonexistent.yaml"})

		err := root.Execute()
		require.Error(t, err)
	})

	t.Run("no args shows usage error", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"run"})

		err := root.Execute()
		require.Error(t, err)
	})

	t.Run("all signals with stdout", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)

		root := rootCmd()
		root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--signals", "traces,metrics,logs", path})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("metrics only with stdout", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)

		root := rootCmd()
		root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--signals", "metrics", path})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("logs only with stdout", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)

		root := rootCmd()
		root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--signals", "logs", "--slow-threshold", "1ms", path})

		err := root.Execute()
		require.NoError(t, err)
	})
}

func TestParseSignals(t *testing.T) {
	t.Parallel()

	t.Run("valid signals", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			input    string
			expected map[string]bool
		}{
			{"traces", map[string]bool{"traces": true}},
			{"traces,metrics,logs", map[string]bool{"traces": true, "metrics": true, "logs": true}},
			{"metrics", map[string]bool{"metrics": true}},
			{" traces , logs ", map[string]bool{"traces": true, "logs": true}},
			{"", map[string]bool{}},
		}

		for _, tt := range tests {
			t.Run(tt.input, func(t *testing.T) {
				t.Parallel()
				result, err := parseSignals(tt.input)
				require.NoError(t, err)
				assert.Equal(t, tt.expected, result)
			})
		}
	})

	t.Run("unknown signal returns error", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name  string
			input string
		}{
			{"typo", "trace"},
			{"mixed valid and invalid", "traces,metric"},
			{"completely unknown", "spans"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				_, err := parseSignals(tt.input)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "unknown signal")
			})
		}
	})
}

func TestRunCommandInvalidSignal(t *testing.T) {
	t.Parallel()

	path := writeTestConfig(t, validConfig)
	root := rootCmd()
	root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--signals", "trace", path})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown signal")
}

func TestRunReplayRejectsSignalsFlag(t *testing.T) {
	t.Parallel()

	path := writeTestConfig(t, "version: 1\nmode: replay\nrecording: rec.jsonl\n")
	root := rootCmd()
	root.SetArgs([]string{"run", "--signals", "traces", path})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--signals is not supported with mode: replay")
	assert.Contains(t, err.Error(), "leave --signals off")
}

func TestRunCommandNegativeSlowThreshold(t *testing.T) {
	t.Parallel()

	path := writeTestConfig(t, validConfig)
	root := rootCmd()
	root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--slow-threshold", "-1s", path})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "slow-threshold")
}

func TestRunCommandSlowThresholdWithoutLogs(t *testing.T) {
	t.Parallel()

	path := writeTestConfig(t, validConfig)
	root := rootCmd()
	root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--slow-threshold", "50ms", path})
	var stderr bytes.Buffer
	root.SetErr(&stderr)

	err := root.Execute()
	require.NoError(t, err)
	assert.Contains(t, stderr.String(), "--slow-threshold has no effect without --signals logs")
}

func TestSemconvFlag(t *testing.T) {
	t.Parallel()

	t.Run("validate with custom semconv dir", func(t *testing.T) {
		t.Parallel()
		semconvDir := t.TempDir()
		myappDir := filepath.Join(semconvDir, "myapp")
		require.NoError(t, os.MkdirAll(myappDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(myappDir, "registry.yaml"), []byte(`
groups:
  - id: registry.myapp
    type: attribute_group
    brief: 'My app attributes.'
    attributes:
      - id: myapp.request_id
        type: string
        brief: 'Request ID.'
        examples: ["abc-123"]
`), 0o600))

		cfg := `
version: 1
services:
  svc:
    operations:
      op:
        duration: 10ms
        domain: myapp
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"validate", "--semconv", semconvDir, path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "Configuration valid")
	})

	t.Run("run with custom semconv dir", func(t *testing.T) {
		t.Parallel()
		semconvDir := t.TempDir()
		myappDir := filepath.Join(semconvDir, "myapp")
		require.NoError(t, os.MkdirAll(myappDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(myappDir, "registry.yaml"), []byte(`
groups:
  - id: registry.myapp
    type: attribute_group
    brief: 'My app attributes.'
    attributes:
      - id: myapp.request_id
        type: string
        brief: 'Request ID.'
        examples: ["abc-123"]
`), 0o600))

		cfg := `
version: 1
services:
  svc:
    operations:
      op:
        duration: 10ms
        domain: myapp
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--semconv", semconvDir, path})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("nonexistent semconv dir", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"validate", "--semconv", "/nonexistent/semconv", path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not exist")
	})

	t.Run("semconv path is a file not a directory", func(t *testing.T) {
		t.Parallel()
		f := filepath.Join(t.TempDir(), "not-a-dir.yaml")
		require.NoError(t, os.WriteFile(f, []byte("hello"), 0o600))

		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"validate", "--semconv", f, path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a directory")
	})
}

var tracesOnly = map[string]bool{signalTraces: true}

func TestCheckEndpointPerSignal(t *testing.T) {
	listen := func(t *testing.T) string {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() })
		return ln.Addr().String()
	}
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	unreachable := closedLn.Addr().String()
	require.NoError(t, closedLn.Close())
	httpOpts := runOptions{protocol: "http/protobuf", protocolSet: true}

	t.Run("metrics only uses metrics endpoint", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", unreachable)
		t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://"+listen(t))
		err := checkEndpoint(httpOpts, "test.yaml", map[string]bool{signalMetrics: true})
		require.NoError(t, err)
	})

	t.Run("logs only uses logs endpoint", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", unreachable)
		t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "http://"+listen(t))
		err := checkEndpoint(httpOpts, "test.yaml", map[string]bool{signalLogs: true})
		require.NoError(t, err)
	})

	t.Run("unreachable signal is named when targets differ", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://"+listen(t))
		t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://"+unreachable)
		err := checkEndpoint(httpOpts, "test.yaml", map[string]bool{signalTraces: true, signalMetrics: true})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot reach OTLP collector for metrics at "+unreachable)
	})

	t.Run("shared target omits signal name", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+unreachable)
		err := checkEndpoint(httpOpts, "test.yaml", map[string]bool{signalTraces: true, signalMetrics: true, signalLogs: true})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot reach OTLP collector at "+unreachable)
	})

	t.Run("no enabled signals skips the check", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+unreachable)
		require.NoError(t, checkEndpoint(httpOpts, "test.yaml", map[string]bool{}))
	})
}

func TestCheckEndpoint(t *testing.T) {
	t.Parallel()

	t.Run("unreachable default endpoint", func(t *testing.T) {
		t.Parallel()
		err := checkEndpoint(runOptions{protocol: "http/protobuf", protocolSet: true}, "test.yaml", tracesOnly)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot reach OTLP collector at localhost:4318")
		assert.Contains(t, err.Error(), "--stdout")
		assert.Contains(t, err.Error(), "--endpoint")
		assert.Contains(t, err.Error(), "Without --duration, motel runs for 1 minute")
		assert.Contains(t, err.Error(), "test.yaml", tracesOnly)
	})

	t.Run("unreachable grpc default endpoint", func(t *testing.T) {
		t.Parallel()
		err := checkEndpoint(runOptions{protocol: "grpc", protocolSet: true}, "test.yaml", tracesOnly)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot reach OTLP collector at localhost:4317")
	})

	t.Run("unreachable custom endpoint", func(t *testing.T) {
		t.Parallel()
		err := checkEndpoint(runOptions{endpoint: "192.0.2.1:9999", endpointSet: true, protocol: "http/protobuf", protocolSet: true}, "test.yaml", tracesOnly)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot reach OTLP collector at 192.0.2.1:9999")
	})

	t.Run("reachable endpoint succeeds", func(t *testing.T) {
		t.Parallel()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer ln.Close() //nolint:errcheck // best-effort close in test

		err = checkEndpoint(runOptions{endpoint: ln.Addr().String(), endpointSet: true, protocol: "http/protobuf", protocolSet: true}, "test.yaml", tracesOnly)
		require.NoError(t, err)
	})

	t.Run("reachable URL endpoint succeeds", func(t *testing.T) {
		t.Parallel()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer ln.Close() //nolint:errcheck // best-effort close in test

		err = checkEndpoint(runOptions{endpoint: "http://" + ln.Addr().String() + "/v1/traces", endpointSet: true, protocol: "http/protobuf", protocolSet: true}, "test.yaml", tracesOnly)
		require.NoError(t, err)
	})

	t.Run("endpoint without port gets default", func(t *testing.T) {
		t.Parallel()
		err := checkEndpoint(runOptions{endpoint: "192.0.2.1", endpointSet: true, protocol: "http/protobuf", protocolSet: true}, "test.yaml", tracesOnly)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "192.0.2.1:4318")
	})

	t.Run("URL endpoint without port gets default", func(t *testing.T) {
		t.Parallel()
		got, err := resolveEndpoint("https://collector.example.com/custom", "http/protobuf")
		require.NoError(t, err)
		assert.Equal(t, "collector.example.com:4318", got.hostPort)
		assert.Equal(t, "https://collector.example.com:4318/custom", got.endpointURL)
	})

	t.Run("unsupported URL scheme is rejected", func(t *testing.T) {
		t.Parallel()
		_, err := resolveEndpoint("ftp://collector.example.com:4318", "http/protobuf")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "scheme must be http or https")
	})

	t.Run("run command fails fast without collector", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"run", "--endpoint", "192.0.2.1:9999", path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot reach OTLP collector")
	})
}

func TestResolveOTLPConfig(t *testing.T) {
	t.Run("env config", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector.example.com:4318")
		t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
		t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "authorization=secret,x-team=platform")
		t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "2500")

		cfg, err := resolveOTLPConfig(runOptions{protocol: "http/protobuf"}, "traces")
		require.NoError(t, err)
		assert.Equal(t, "http://collector.example.com:4318", cfg.endpoint)
		assert.Equal(t, "grpc", cfg.protocol)
		assert.Equal(t, map[string]string{"authorization": "secret", "x-team": "platform"}, cfg.headers)
		assert.Equal(t, 2500*time.Millisecond, cfg.timeout)
	})

	t.Run("flags override env", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "env.example.com:4318")
		t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")
		t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "authorization=secret")

		cfg, err := resolveOTLPConfig(runOptions{
			endpoint:    "flag.example.com:4318",
			endpointSet: true,
			protocol:    "http/protobuf",
			protocolSet: true,
			headers:     "x-flag=yes",
			headersSet:  true,
		}, "traces")
		require.NoError(t, err)
		assert.Equal(t, "flag.example.com:4318", cfg.endpoint)
		assert.Equal(t, "http/protobuf", cfg.protocol)
		assert.Equal(t, map[string]string{"x-flag": "yes"}, cfg.headers)
	})

	t.Run("signal env overrides generic env", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "generic.example.com:4318")
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "traces.example.com:4318")

		cfg, err := resolveOTLPConfig(runOptions{protocol: "http/protobuf"}, "traces")
		require.NoError(t, err)
		assert.Equal(t, "traces.example.com:4318", cfg.endpoint)
	})

	t.Run("insecure from env", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")

		cfg, err := resolveOTLPConfig(runOptions{protocol: "http/protobuf"}, "traces")
		require.NoError(t, err)
		assert.True(t, cfg.insecure)
	})

	t.Run("insecure flag overrides env", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "true")

		cfg, err := resolveOTLPConfig(runOptions{protocol: "http/protobuf", insecureSet: true, insecure: false}, "traces")
		require.NoError(t, err)
		assert.False(t, cfg.insecure)
	})

	t.Run("invalid insecure env errors", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_INSECURE", "notabool")

		_, err := resolveOTLPConfig(runOptions{protocol: "http/protobuf"}, "traces")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid OTLP insecure value")
	})

	t.Run("timeout as duration string", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "5s")

		cfg, err := resolveOTLPConfig(runOptions{protocol: "http/protobuf"}, "traces")
		require.NoError(t, err)
		assert.Equal(t, 5*time.Second, cfg.timeout)
	})

	t.Run("invalid timeout env errors", func(t *testing.T) {
		t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "soon")

		_, err := resolveOTLPConfig(runOptions{protocol: "http/protobuf"}, "traces")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid OTLP timeout")
	})

	t.Run("unset protocol falls back to default", func(t *testing.T) {
		cfg, err := resolveOTLPConfig(runOptions{}, "traces")
		require.NoError(t, err)
		assert.Equal(t, "http/protobuf", cfg.protocol)
	})
}

func TestDoctorCommandRedactsHeaders(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "authorization=secret")
	root := rootCmd()
	root.SetArgs([]string{"doctor", "--endpoint", "192.0.2.1:9999"})
	var out bytes.Buffer
	root.SetOut(&out)

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, out.String(), "authorization=<redacted>")
	assert.NotContains(t, out.String(), "secret")
}

func TestDoctorCommandReportsCanaryExportFailure(t *testing.T) {
	// A listener that accepts TCP connections but immediately closes them passes
	// the TCP reachability check yet fails the OTLP canary export.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close() //nolint:errcheck // best-effort close in test
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	root := rootCmd()
	root.SetArgs([]string{"doctor", "--endpoint", ln.Addr().String(), "--insecure", "--timeout", "1s"})
	var out bytes.Buffer
	root.SetOut(&out)

	err = root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "canary trace export failed")
	assert.Contains(t, out.String(), "TCP check: ok")
	assert.NotContains(t, out.String(), "Canary trace: sent")
}

func TestCheckCommand(t *testing.T) {
	t.Parallel()

	t.Run("passing checks", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "PASS  max-depth:")
		assert.Contains(t, out.String(), "PASS  max-fan-out:")
		assert.Contains(t, out.String(), "PASS  max-spans:")
		assert.Contains(t, out.String(), "path:")
		assert.Contains(t, out.String(), "worst:")
	})

	t.Run("failing depth limit", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", "--max-depth", "0", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "one or more checks failed")
		assert.Contains(t, out.String(), "FAIL  max-depth:")
	})

	t.Run("failing fan-out limit", func(t *testing.T) {
		t.Parallel()
		cfg := `
version: 1
services:
  gateway:
    operations:
      request:
        duration: 5ms
        calls:
          - target: backend.op
            count: 5
  backend:
    operations:
      op:
        duration: 10ms
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"check", "--max-fan-out", "1", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, out.String(), "FAIL  max-fan-out:")
	})

	t.Run("failing spans limit", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", "--max-spans", "1", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, out.String(), "FAIL  max-spans:")
	})

	t.Run("static only with samples 0", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", "--samples", "0", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "static worst-case")
		assert.NotContains(t, out.String(), "observed")
		assert.NotContains(t, out.String(), "p50:")
	})

	t.Run("percentile lines with samples", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", "--seed", "42", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "p50:")
		assert.Contains(t, out.String(), "p95:")
		assert.Contains(t, out.String(), "p99:")
		assert.Contains(t, out.String(), "samples)")
	})

	t.Run("swarm sample strategy", func(t *testing.T) {
		t.Parallel()
		cfg := `
version: 1
services:
  gateway:
    operations:
      root:
        duration: 10ms
        calls:
          - target: backend.work
            probability: 0.000000000000001
  backend:
    operations:
      work:
        duration: 10ms
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"check", "--samples", "1", "--seed", "42", "--sample-strategy", "swarm", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "PASS  max-spans: 2 static worst-case, 2 observed/1 samples")
	})

	t.Run("invalid sample strategy", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", "--sample-strategy", "bogus", path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid sample strategy")
	})

	t.Run("checks file thresholds pass", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		checksPath := writeTestFile(t, "checks.yaml", `
version: 1
checks:
  max_depth: 1
  max_fan_out: 1
  max_spans: 2
  p99_depth: 1
  p95_spans: 2
`)
		root := rootCmd()
		root.SetArgs([]string{"check", "--seed", "42", "--checks", checksPath, path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "PASS  max-depth: 1 (limit: 1)")
		assert.Contains(t, out.String(), "PASS  max-fan-out: 1 (limit: 1)")
		assert.Contains(t, out.String(), "PASS  max-spans: 2 static worst-case")
		assert.Contains(t, out.String(), "PASS  p99-depth: 1 (limit: 1)")
		assert.Contains(t, out.String(), "PASS  p95-spans: 2 (limit: 2)")
	})

	t.Run("checks file static threshold fails", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		checksPath := writeTestFile(t, "checks.yaml", `
version: 1
checks:
  max_depth: 0
`)
		root := rootCmd()
		root.SetArgs([]string{"check", "--checks", checksPath, path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "one or more checks failed")
		assert.Contains(t, out.String(), "FAIL  max-depth: 1 (limit: 0)")
	})

	t.Run("checks file percentile threshold fails", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		checksPath := writeTestFile(t, "checks.yaml", `
version: 1
checks:
  p99_depth: 0
`)
		root := rootCmd()
		root.SetArgs([]string{"check", "--seed", "42", "--checks", checksPath, path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "one or more checks failed")
		assert.Contains(t, out.String(), "FAIL  p99-depth: 1 (limit: 0)")
	})

	t.Run("limit flags override checks file", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		checksPath := writeTestFile(t, "checks.yaml", `
version: 1
checks:
  max_depth: 0
`)
		root := rootCmd()
		root.SetArgs([]string{"check", "--checks", checksPath, "--max-depth", "1", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "PASS  max-depth: 1 (limit: 1)")
	})

	t.Run("percentile checks require sampling", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		checksPath := writeTestFile(t, "checks.yaml", `
version: 1
checks:
  p95_depth: 1
`)
		root := rootCmd()
		root.SetArgs([]string{"check", "--samples", "0", "--checks", checksPath, path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "percentile checks require --samples greater than 0")
	})

	t.Run("with seed for reproducibility", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)

		run := func() string {
			root := rootCmd()
			root.SetArgs([]string{"check", "--seed", "42", path})
			var out bytes.Buffer
			root.SetOut(&out)
			err := root.Execute()
			require.NoError(t, err)
			return out.String()
		}
		assert.Equal(t, run(), run())
	})

	t.Run("max-spans-per-trace flag", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", "--max-spans-per-trace", "2", "--seed", "1", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "observed")
	})

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"check", "/nonexistent.yaml"})

		err := root.Execute()
		require.Error(t, err)
	})

	t.Run("no args", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"check"})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "missing topology file")
	})

	t.Run("negative limit rejected", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", "--max-depth", "-1", path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "non-negative")
	})

	t.Run("invalid config", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, `
version: 1
services:
  svc:
    operations:
      op:
        duration: bad
traffic:
  rate: 10/s
`)
		root := rootCmd()
		root.SetArgs([]string{"check", path})

		err := root.Execute()
		require.Error(t, err)
	})

	t.Run("validation error", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, `
version: 1
services:
  svc:
    operations:
      op:
        duration: 10ms
        calls:
          - nonexistent.op
traffic:
  rate: 10/s
`)
		root := rootCmd()
		root.SetArgs([]string{"check", path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unknown operation")
	})

	t.Run("semconv flag", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		root := rootCmd()
		root.SetArgs([]string{"check", "--semconv", "/nonexistent", path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not exist")
	})
}

func TestImportCommand(t *testing.T) {
	t.Parallel()

	stdouttraceSpans := strings.Join([]string{
		`{"Name":"request","SpanContext":{"TraceID":"t1","SpanID":"s1"},"Parent":{"TraceID":"t1","SpanID":"0000000000000000"},"StartTime":"2024-01-01T00:00:00Z","EndTime":"2024-01-01T00:00:00.050Z","Attributes":[],"Status":{"Code":"Unset"},"InstrumentationScope":{"Name":"gateway"}}`,
		`{"Name":"query","SpanContext":{"TraceID":"t1","SpanID":"s2"},"Parent":{"TraceID":"t1","SpanID":"s1"},"StartTime":"2024-01-01T00:00:00.010Z","EndTime":"2024-01-01T00:00:00.040Z","Attributes":[],"Status":{"Code":"Unset"},"InstrumentationScope":{"Name":"db"}}`,
	}, "\n")

	t.Run("from file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "traces.jsonl")
		require.NoError(t, os.WriteFile(path, []byte(stdouttraceSpans), 0o600))

		root := rootCmd()
		root.SetArgs([]string{"import", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "gateway:")
		assert.Contains(t, out.String(), "db:")
	})

	t.Run("explicit format", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "traces.jsonl")
		require.NoError(t, os.WriteFile(path, []byte(stdouttraceSpans), 0o600))

		root := rootCmd()
		root.SetArgs([]string{"import", "--format", "stdouttrace", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "gateway:")
	})

	t.Run("nonexistent file", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"import", "/nonexistent/traces.json"})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "opening input")
	})

	t.Run("empty file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "empty.jsonl")
		require.NoError(t, os.WriteFile(path, []byte(""), 0o600))

		root := rootCmd()
		root.SetArgs([]string{"import", path})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no spans found")
		assert.Contains(t, err.Error(), "motel import")
	})

	t.Run("min-traces flag warns", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "traces.jsonl")
		require.NoError(t, os.WriteFile(path, []byte(stdouttraceSpans), 0o600))

		root := rootCmd()
		root.SetArgs([]string{"import", "--min-traces", "10", path})
		var out, stderr bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&stderr)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), "only 1 trace")
	})

	t.Run("meta summary format", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "parent-data.csv")
		input := strings.Join([]string{
			"parent_name,children_set,num_calls,num_returning_calls,concurrency_rate,profile",
			`root,"{'childA', 'childB'}",2,2,1,ads`,
			`root,"{'fetchOnly'}",1,1,0,fetch`,
		}, "\n")
		require.NoError(t, os.WriteFile(path, []byte(input), 0o600))

		root := rootCmd()
		root.SetArgs([]string{"import", "--format", "meta-summary", "--profile", "ads", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "meta-root-")
		assert.Contains(t, out.String(), "meta-childa-")
		assert.Contains(t, out.String(), "meta.ingress_id: root")
		assert.Contains(t, out.String(), "meta.ingress_id: childA")
		assert.NotContains(t, out.String(), "meta.ingress_id: fetchOnly")
	})
}

func TestRunStdoutImportRoundTrip(t *testing.T) {
	// Not parallel: swaps os.Stdout, which the stdouttrace exporter writes to.
	// Regression test for issue 146: the stdouttrace parser used the constant
	// instrumentation scope name as the service name, collapsing every span
	// into one service named after the Go module path.
	topoPath := writeTestConfig(t, validConfig)

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = w

	var traces bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = traces.ReadFrom(r)
	}()

	runCmd := rootCmd()
	runCmd.SetArgs([]string{"run", "--stdout", "--duration", "100ms", topoPath})
	runErr := runCmd.Execute()

	w.Close()
	os.Stdout = origStdout
	<-done
	require.NoError(t, runErr)
	require.NotEmpty(t, traces.Bytes(), "run --stdout produced no trace output")

	dir := t.TempDir()
	tracesPath := filepath.Join(dir, "traces.jsonl")
	require.NoError(t, os.WriteFile(tracesPath, traces.Bytes(), 0o600))

	importCmd := rootCmd()
	importCmd.SetArgs([]string{"import", tracesPath})
	var inferred bytes.Buffer
	importCmd.SetOut(&inferred)
	require.NoError(t, importCmd.Execute())
	assert.Contains(t, inferred.String(), "gateway:")
	assert.Contains(t, inferred.String(), "backend:")
	assert.NotContains(t, inferred.String(), "github.com/andrewh/motel")

	inferredPath := filepath.Join(dir, "inferred.yaml")
	require.NoError(t, os.WriteFile(inferredPath, inferred.Bytes(), 0o600))

	validateCmd := rootCmd()
	validateCmd.SetArgs([]string{"validate", inferredPath})
	var validateOut bytes.Buffer
	validateCmd.SetOut(&validateOut)
	require.NoError(t, validateCmd.Execute())
}

// mockShutdownable records shutdown calls and executes a configurable function.
type mockShutdownable struct {
	shutdownFunc func(context.Context) error
	called       atomic.Bool
	shutdownAt   atomic.Int64
}

func (m *mockShutdownable) Shutdown(ctx context.Context) error {
	m.called.Store(true)
	m.shutdownAt.Store(time.Now().UnixNano())
	if m.shutdownFunc != nil {
		return m.shutdownFunc(ctx)
	}
	return nil
}

func TestShutdownAllBasic(t *testing.T) {
	t.Parallel()

	items := make([]*mockShutdownable, 5)
	for i := range items {
		items[i] = &mockShutdownable{}
	}

	ctx := context.Background()
	shutdownAll(ctx, items, "test")

	for i, item := range items {
		assert.True(t, item.called.Load(), "item %d was not shut down", i)
	}
}

func TestShutdownAllConcurrent(t *testing.T) {
	t.Parallel()

	const n = 10
	items := make([]*mockShutdownable, n)
	for i := range items {
		items[i] = &mockShutdownable{
			shutdownFunc: func(ctx context.Context) error {
				time.Sleep(100 * time.Millisecond)
				return nil
			},
		}
	}

	start := time.Now()
	shutdownAll(context.Background(), items, "test")
	elapsed := time.Since(start)

	// Sequential would take n*100ms = 1s. Concurrent should be ~100ms.
	assert.Less(t, elapsed, 500*time.Millisecond,
		"expected concurrent shutdown in ~100ms, got %v", elapsed)

	for i, item := range items {
		assert.True(t, item.called.Load(), "item %d was not shut down", i)
	}
}

func TestShutdownAllErrorDoesNotBlock(t *testing.T) {
	// Not parallel: swaps os.Stderr which is a global.
	items := []*mockShutdownable{
		{},
		{shutdownFunc: func(ctx context.Context) error {
			return fmt.Errorf("provider broken")
		}},
		{},
	}

	origStderr := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w

	shutdownAll(context.Background(), items, "test widget")

	w.Close()
	os.Stderr = origStderr
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)

	for i, item := range items {
		assert.True(t, item.called.Load(), "item %d was not shut down", i)
	}
	assert.Contains(t, buf.String(), "error shutting down test widget")
	assert.Contains(t, buf.String(), "provider broken")
}

func TestShutdownAllRespectsContext(t *testing.T) {
	// Not parallel: swaps os.Stderr which is a global.

	items := []*mockShutdownable{
		{},
		{shutdownFunc: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}},
		{},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	// Capture stderr to suppress expected error log.
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w

	start := time.Now()
	shutdownAll(ctx, items, "test")
	elapsed := time.Since(start)

	w.Close()
	os.Stderr = origStderr
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)

	assert.Less(t, elapsed, time.Second,
		"expected shutdownAll to return after context deadline, got %v", elapsed)

	for i, item := range items {
		assert.True(t, item.called.Load(), "item %d was not shut down", i)
	}
	assert.Contains(t, buf.String(), "context deadline exceeded")
}

func TestRunCommandTimeOffset(t *testing.T) {
	t.Parallel()

	path := writeTestConfig(t, validConfig)
	root := rootCmd()
	root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--time-offset", "-1h", path})

	err := root.Execute()
	require.NoError(t, err)
}

func TestRunCommandRealtime(t *testing.T) {
	t.Parallel()

	path := writeTestConfig(t, validConfig)
	root := rootCmd()
	root.SetArgs([]string{"run", "--stdout", "--duration", "200ms", "--realtime", path})

	err := root.Execute()
	require.NoError(t, err)
}

func TestRunCommandRealtimeWithTimeOffset(t *testing.T) {
	t.Parallel()

	path := writeTestConfig(t, validConfig)
	root := rootCmd()
	root.SetArgs([]string{"run", "--stdout", "--duration", "100ms", "--realtime", "--time-offset", "-1h", path})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--realtime and --time-offset cannot be used together")
}

func TestEmitCommand(t *testing.T) {
	t.Parallel()

	t.Run("minimal stdout", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"emit", "--service", "api", "--operation", "GET /health", "--stdout"})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("missing service", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"emit", "--operation", "request", "--stdout"})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--service is required")
	})

	t.Run("missing operation", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"emit", "--service", "api", "--stdout"})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--operation is required")
	})

	t.Run("count generates expected traces", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"emit", "--service", "api", "--operation", "request", "--count", "5", "--stdout"})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("attr key=value", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{
			"emit", "--service", "deploy", "--operation", "rollout",
			"--attr", "version=1.2.3", "--attr", "env=prod",
			"--stdout",
		})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("invalid attr format", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{
			"emit", "--service", "api", "--operation", "request",
			"--attr", "noequals",
			"--stdout",
		})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "key=value")
	})

	t.Run("with span-duration and error rate", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{
			"emit", "--service", "api", "--operation", "GET /users",
			"--span-duration", "50ms", "--error-rate", "5%",
			"--count", "10", "--stdout",
		})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("duration controls simulation time", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{
			"emit", "--service", "api", "--operation", "request",
			"--duration", "200ms", "--rate", "100/s", "--stdout",
		})
		var stderr bytes.Buffer
		root.SetErr(&stderr)

		err := root.Execute()
		require.NoError(t, err)

		var stats struct {
			Traces int64 `json:"traces"`
		}
		require.NoError(t, json.Unmarshal(stderr.Bytes(), &stats))
		assert.Greater(t, stats.Traces, int64(1), "duration-based emit should produce multiple traces")
	})

	t.Run("duration with count stops at count", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{
			"emit", "--service", "api", "--operation", "request",
			"--duration", "2s", "--count", "3", "--stdout",
		})
		var stderr bytes.Buffer
		root.SetErr(&stderr)

		err := root.Execute()
		require.NoError(t, err)

		var stats struct {
			Traces int64 `json:"traces"`
		}
		require.NoError(t, json.Unmarshal(stderr.Bytes(), &stats))
		assert.Equal(t, int64(3), stats.Traces, "should stop at --count")
	})

	t.Run("count zero exits immediately", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{
			"emit", "--service", "api", "--operation", "request",
			"--count", "0", "--stdout",
		})

		err := root.Execute()
		require.NoError(t, err)
	})

	t.Run("no output destination fails", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"emit", "--service", "api", "--operation", "request", "--endpoint", "192.0.2.1:9999"})

		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot reach OTLP collector")
	})
}

func TestShutdownAllEmpty(t *testing.T) {
	t.Parallel()

	// Should not panic or hang.
	shutdownAll(context.Background(), []*mockShutdownable{}, "test")
}

func TestMetricShutdownExporterOrder(t *testing.T) {
	t.Parallel()

	var exporterShutdownAt atomic.Int64
	exporter := &mockShutdownable{
		shutdownFunc: func(ctx context.Context) error {
			exporterShutdownAt.Store(time.Now().UnixNano())
			return nil
		},
	}

	providers := make([]*mockShutdownable, 5)
	for i := range providers {
		providers[i] = &mockShutdownable{
			shutdownFunc: func(ctx context.Context) error {
				time.Sleep(50 * time.Millisecond)
				return nil
			},
		}
	}

	// Replicate the metrics shutdown pattern: drain providers, then shut down exporter.
	ctx := context.Background()
	shutdownAll(ctx, providers, "meter provider")
	_ = exporter.Shutdown(ctx)

	exporterTime := exporterShutdownAt.Load()
	for i, p := range providers {
		assert.Less(t, p.shutdownAt.Load(), exporterTime,
			"provider %d shut down after exporter", i)
	}
}

func TestValidateCommandSemconvMetricWarnings(t *testing.T) {
	t.Parallel()

	t.Run("warns on type and unit mismatch", func(t *testing.T) {
		t.Parallel()
		cfg := `
version: 1
services:
  gateway:
    metrics:
      - name: http.server.request.duration
        type: counter
        unit: ms
    operations:
      handle:
        duration: 50ms
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)

		require.NoError(t, root.Execute())
		assert.Contains(t, out.String(), "Configuration valid", "warnings must not fail validation")
		assert.Contains(t, errOut.String(), `type "counter" does not match semantic convention instrument "histogram"`)
		assert.Contains(t, errOut.String(), `unit "ms" does not match semantic convention unit "s"`)
	})

	t.Run("warns on operation-level metric mismatch", func(t *testing.T) {
		t.Parallel()
		cfg := `
version: 1
services:
  gateway:
    operations:
      handle:
        duration: 50ms
        metrics:
          - name: http.server.active_requests
            type: updowncounter
            unit: ms
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)

		require.NoError(t, root.Execute())
		assert.Contains(t, errOut.String(), `service "gateway" operation "handle"`)
		assert.Contains(t, errOut.String(), `unit "ms" does not match semantic convention unit "{request}"`)
	})

	t.Run("no warnings for compliant or custom metrics", func(t *testing.T) {
		t.Parallel()
		cfg := `
version: 1
services:
  gateway:
    metrics:
      - name: http.server.request.duration
        type: histogram
        unit: s
      - name: my.custom.metric
        type: counter
        unit: ms
    operations:
      handle:
        duration: 50ms
traffic:
  rate: 10/s
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		var out, errOut bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&errOut)

		require.NoError(t, root.Execute())
		assert.NotContains(t, errOut.String(), "warning:")
	})
}

func TestValidateCommandSemconvUnsetUnitWarning(t *testing.T) {
	t.Parallel()
	cfg := `
version: 1
services:
  gateway:
    metrics:
      - name: http.server.request.duration
        type: histogram
    operations:
      handle:
        duration: 50ms
traffic:
  rate: 10/s
`
	path := writeTestConfig(t, cfg)
	root := rootCmd()
	root.SetArgs([]string{"validate", path})
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)

	require.NoError(t, root.Execute())
	assert.Contains(t, errOut.String(), `unit is not set; semantic convention specifies "s"`)
	assert.NotContains(t, errOut.String(), `unit ""`)
}

func newLogWarningsRegistry(t *testing.T) *semconv.Registry {
	t.Helper()
	fsys := fstest.MapFS{
		"log/registry.yaml": &fstest.MapFile{
			Data: []byte(`
groups:
  - id: registry.log
    type: attribute_group
    brief: 'Log attributes.'
    attributes:
      - id: log.iostream
        type:
          members:
            - id: stdout
              value: 'stdout'
              brief: 'Standard output.'
            - id: stderr
              value: 'stderr'
              brief: 'Standard error.'
        brief: 'The stream the log was emitted to.'
      - id: log.record.uid
        type: string
        brief: 'Unique identifier of the log record.'
      - id: log.legacy.field
        type: string
        brief: 'Old field.'
        deprecated: 'Use log.record.uid instead.'
`),
		},
	}
	reg, err := semconv.Load(fsys)
	require.NoError(t, err)
	return reg
}

func TestSemconvLogWarnings(t *testing.T) {
	t.Parallel()
	reg := newLogWarningsRegistry(t)

	cfg := &synth.Config{
		Services: []synth.ServiceConfig{
			{
				Name: "gateway",
				Logs: []synth.LogConfig{
					{
						Severity: "INFO",
						Body:     "started",
						Attributes: map[string]synth.AttributeValueConfig{
							"log.legacy.field": {Value: "x"},
						},
					},
				},
				Operations: []synth.OperationConfig{
					{
						Name: "handle",
						Logs: []synth.LogConfig{
							{
								Severity: "ERROR",
								Body:     "boom",
								Attributes: map[string]synth.AttributeValueConfig{
									"log.iostream":   {Value: "syslog"},
									"log.record.uid": {Value: "abc"},
									"my.custom.attr": {Value: 42},
								},
							},
						},
					},
				},
			},
		},
	}

	warnings := semconvLogWarnings(cfg, reg)
	require.Len(t, warnings, 2)
	assert.Contains(t, warnings[0], `service "gateway" log[0]`)
	assert.Contains(t, warnings[0], `"log.legacy.field" is deprecated`)
	assert.Contains(t, warnings[1], `service "gateway" operation "handle" log[0]`)
	assert.Contains(t, warnings[1], `"log.iostream": value syslog is not a member`)
}

func TestSemconvLogWarnings_ValidEnumValue(t *testing.T) {
	t.Parallel()
	reg := newLogWarningsRegistry(t)

	cfg := &synth.Config{
		Services: []synth.ServiceConfig{
			{
				Name: "gateway",
				Logs: []synth.LogConfig{
					{
						Severity: "INFO",
						Body:     "ok",
						Attributes: map[string]synth.AttributeValueConfig{
							"log.iostream": {Value: "stdout"},
						},
					},
				},
			},
		},
	}

	assert.Empty(t, semconvLogWarnings(cfg, reg))
}

func TestNewRunRng(t *testing.T) {
	t.Parallel()

	t.Run("same seed and stream produce identical sequences", func(t *testing.T) {
		t.Parallel()
		a := newRunRng(42, rngStreamEngine)
		b := newRunRng(42, rngStreamEngine)
		for range 10 {
			assert.Equal(t, a.Uint64(), b.Uint64())
		}
	})

	t.Run("different streams diverge", func(t *testing.T) {
		t.Parallel()
		a := newRunRng(42, rngStreamEngine)
		b := newRunRng(42, rngStreamMetrics)
		assert.NotEqual(t, a.Uint64(), b.Uint64())
	})
}

func TestImportReport(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.md")
	root := rootCmd()
	root.SetArgs([]string{"import", "../../pkg/synth/traceimport/testdata/single-trace-otlp.json", "--report", report})
	var out, diagnostics bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&diagnostics)
	require.NoError(t, root.Execute())
	require.Contains(t, diagnostics.String(), "insufficient evidence")
	require.NotContains(t, out.String(), "# Trace import report")
	data, err := os.ReadFile(report)
	require.NoError(t, err)
	require.Contains(t, string(data), "# Trace import report")
	require.Contains(t, string(data), "insufficient_evidence")
	cfg, err := synth.ParseConfig(out.Bytes())
	require.NoError(t, err)
	require.NotNil(t, cfg.Import)
}

const replayTopology = "version: 1\nmode: replay\nrecording: rec.jsonl\n"

const replayRecording = `{"trace_id":"t1","spans":[` +
	`{"span_id":"a","service":"api","operation":"GET /x","start":"2024-01-01T00:00:00Z","end":"2024-01-01T00:00:00.1Z"},` +
	`{"span_id":"b","parent_id":"a","service":"db","operation":"query","start":"2024-01-01T00:00:00.01Z","end":"2024-01-01T00:00:00.06Z"}]}
{"trace_id":"t2","spans":[` +
	`{"span_id":"c","service":"api","operation":"GET /x","start":"2024-01-01T00:00:01Z","end":"2024-01-01T00:00:01.1Z"}]}
`

func writeReplayFixture(t *testing.T, recording *string) string {
	t.Helper()
	dir := t.TempDir()
	topoPath := filepath.Join(dir, "replay.yaml")
	require.NoError(t, os.WriteFile(topoPath, []byte(replayTopology), 0o600))
	if recording != nil {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "rec.jsonl"), []byte(*recording), 0o600))
	}
	return topoPath
}

func TestValidateReplayTopology(t *testing.T) {
	t.Parallel()

	t.Run("valid recording", func(t *testing.T) {
		t.Parallel()
		rec := replayRecording
		path := writeReplayFixture(t, &rec)
		root := rootCmd()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs([]string{"validate", path})
		require.NoError(t, root.Execute())
		assert.Contains(t, out.String(), "Configuration valid (replay): 2 traces, 3 spans across 2 services")
	})

	t.Run("missing recording", func(t *testing.T) {
		t.Parallel()
		path := writeReplayFixture(t, nil)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		err := root.Execute()
		require.Error(t, err)
		assert.ErrorIs(t, err, os.ErrNotExist)
		assert.Contains(t, err.Error(), "opening recording")
	})

	t.Run("empty recording", func(t *testing.T) {
		t.Parallel()
		empty := ""
		path := writeReplayFixture(t, &empty)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "contains no spans")
	})

	t.Run("malformed recording", func(t *testing.T) {
		t.Parallel()
		bad := "not json\n"
		path := writeReplayFixture(t, &bad)
		root := rootCmd()
		root.SetArgs([]string{"validate", path})
		err := root.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "reading recording")
	})

	t.Run("URL topology with relative recording", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(replayTopology))
		}))
		t.Cleanup(srv.Close)
		root := rootCmd()
		root.SetArgs([]string{"validate", srv.URL + "/replay.yaml"})
		err := root.Execute()
		require.Error(t, err)
		assert.ErrorIs(t, err, synth.ErrRemoteRecording)
	})
}
