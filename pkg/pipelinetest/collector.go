package pipelinetest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"
)

// BinaryEnv names the environment variable that overrides the collector
// binary the harness runs. When unset, the harness looks for "otelcol" on
// PATH.
const BinaryEnv = "MOTEL_COLLECTOR_BIN"

// ErrNoCollector is returned by Start when no collector binary can be found.
// Tests use errors.Is to skip when the harness cannot run.
var ErrNoCollector = errors.New("no collector binary found")

// CollectorBinary resolves the collector binary path from BinaryEnv, falling
// back to "otelcol" on PATH. The boolean reports whether one was found.
func CollectorBinary() (string, bool) {
	if p := os.Getenv(BinaryEnv); p != "" {
		if _, err := os.Stat(p); err == nil { //nolint:gosec // collector path is operator-controlled
			return p, true
		}
		return "", false
	}
	if p, err := exec.LookPath("otelcol"); err == nil {
		return p, true
	}
	return "", false
}

// SupportsComponent reports whether the collector binary advertises a
// component with the given name in its `components` output (for example
// "tail_sampling"), so tests can skip cleanly on builds that lack an optional
// component. It parses the output structurally and matches component names
// only, not module paths, and returns false when no binary is available or the
// subcommand fails. The component set is resolved once per binary path.
func SupportsComponent(name string) bool {
	bin, ok := CollectorBinary()
	if !ok {
		return false
	}
	names, err := componentNames(bin)
	if err != nil {
		return false
	}
	_, ok = names[name]
	return ok
}

// componentsTimeout bounds the "components" probe so a hung collector binary
// cannot stall the test suite.
const componentsTimeout = 30 * time.Second

var (
	componentsMu    sync.Mutex
	componentsCache = map[string]map[string]struct{}{}
)

// componentNames returns the set of component names the binary advertises,
// unioned across every component kind, caching the result per binary path. The
// returned set is shared and must not be mutated. The collector subprocess runs
// without the lock held, so a slow probe does not block other callers.
func componentNames(bin string) (map[string]struct{}, error) {
	componentsMu.Lock()
	cached, ok := componentsCache[bin]
	componentsMu.Unlock()
	if ok {
		return cached, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), componentsTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "components").Output()
	if err != nil {
		return nil, fmt.Errorf("listing collector components: %w", err)
	}

	type entry struct {
		Name string `yaml:"name"`
	}
	var doc struct {
		Receivers  []entry `yaml:"receivers"`
		Processors []entry `yaml:"processors"`
		Exporters  []entry `yaml:"exporters"`
		Connectors []entry `yaml:"connectors"`
		Extensions []entry `yaml:"extensions"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		return nil, err
	}

	set := make(map[string]struct{})
	for _, kind := range [][]entry{doc.Receivers, doc.Processors, doc.Exporters, doc.Connectors, doc.Extensions} {
		for _, e := range kind {
			if e.Name != "" {
				set[e.Name] = struct{}{}
			}
		}
	}

	componentsMu.Lock()
	componentsCache[bin] = set
	componentsMu.Unlock()
	return set, nil
}

// tracesConfigTemplate is the shared skeleton for a single-traces-pipeline
// collector config: OTLP in, OTLP out, a health check. TracesConfig injects
// the processor stage into the {{.ProcessorsBlock}} and {{.ProcessorsList}}
// slots; Start fills in the remaining connection fields.
const tracesConfigTemplate = `receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:{{.OTLPHTTPPort}}
{{.ProcessorsBlock}}exporters:
  otlphttp:
    endpoint: {{.SinkURL}}
    compression: none
extensions:
  health_check:
    endpoint: 127.0.0.1:{{.HealthPort}}
service:
  extensions: [health_check]
  pipelines:
    traces:
      receivers: [otlp]
{{.ProcessorsList}}      exporters: [otlphttp]
  telemetry:
    metrics:
      level: none
    logs:
      level: warn
`

// TracesConfig renders a collector config for a single traces pipeline whose
// processor stage is defs and names. defs is the YAML body of the top-level
// `processors:` map, indented two spaces as it appears under that key (empty
// for a pass-through pipeline); names are the processors the pipeline
// references, in order. The result is a text/template Start renders with the
// connection details (OTLPHTTPPort, HealthPort, SinkURL), so it is suitable to
// pass straight to Start. Callers that vary only the processor stage share one
// skeleton instead of copying the whole config.
func TracesConfig(defs string, names ...string) string {
	var block string
	if strings.TrimSpace(defs) != "" {
		block = "processors:\n" + defs
		if !strings.HasSuffix(block, "\n") {
			block += "\n"
		}
	}
	var list string
	if len(names) > 0 {
		list = "      processors: [" + strings.Join(names, ", ") + "]\n"
	}
	return strings.NewReplacer(
		"{{.ProcessorsBlock}}", block,
		"{{.ProcessorsList}}", list,
	).Replace(tracesConfigTemplate)
}

// configParams are the template fields the harness fills in. A custom config
// passed to Start may reference any of them.
type configParams struct {
	OTLPHTTPPort int
	HealthPort   int
	SinkURL      string
	SinkURLs     []string
}

// Collector is a running OpenTelemetry Collector subprocess.
type Collector struct {
	// OTLPEndpoint is the host:port of the collector's OTLP/HTTP receiver,
	// ready for an otlptracehttp exporter.
	OTLPEndpoint string

	cmd        *exec.Cmd
	stderrPath string
	done       chan struct{}
	waitErr    error
}

// Start launches a collector that forwards traces to sink and waits until it
// reports healthy. The config is a text/template; pass "" for a pass-through
// pipeline. Available template fields: OTLPHTTPPort, HealthPort, SinkURL.
//
// The caller owns the returned Collector and must call Stop. If no collector
// binary is available, Start returns ErrNoCollector.
func Start(sink *Sink, config string) (*Collector, error) {
	return StartMulti(config, sink)
}

// StartMulti is Start for pipelines with more than one destination, such as a
// routing pipeline that fans traces out to several backends. Each sink is one
// backend; the config template addresses them positionally as
// {{index .SinkURLs 0}}, {{index .SinkURLs 1}}, and so on. The full set of
// template fields is OTLPHTTPPort, HealthPort, SinkURLs, and SinkURL, where
// {{.SinkURL}} remains an alias for the first sink, so single-sink configs
// work unchanged.
func StartMulti(config string, sinks ...*Sink) (*Collector, error) {
	bin, ok := CollectorBinary()
	if !ok {
		return nil, ErrNoCollector
	}
	if len(sinks) == 0 {
		return nil, errors.New("no sinks provided")
	}
	if config == "" {
		config = TracesConfig("")
	}

	otlpPort, err := freePort()
	if err != nil {
		return nil, fmt.Errorf("allocate OTLP port: %w", err)
	}
	healthPort, err := freePort()
	if err != nil {
		return nil, fmt.Errorf("allocate health port: %w", err)
	}

	urls := make([]string, len(sinks))
	for i, s := range sinks {
		urls[i] = s.URL()
	}
	rendered, err := renderConfig(config, configParams{
		OTLPHTTPPort: otlpPort,
		HealthPort:   healthPort,
		SinkURL:      urls[0],
		SinkURLs:     urls,
	})
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp("", "motel-pipelinetest-")
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(dir)
		}
	}()
	configPath := filepath.Join(dir, "collector.yaml")
	if err := os.WriteFile(configPath, []byte(rendered), 0o600); err != nil {
		return nil, err
	}
	stderrPath := filepath.Join(dir, "collector.stderr")
	stderr, err := os.Create(stderrPath) //nolint:gosec // path is inside a directory created by os.MkdirTemp
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(bin, "--config", configPath) //nolint:gosec,noctx // binary path is operator-controlled; lifetime is managed by Stop
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stderr.Close()
		return nil, fmt.Errorf("start collector: %w", err)
	}
	started = true

	c := &Collector{
		OTLPEndpoint: fmt.Sprintf("127.0.0.1:%d", otlpPort),
		cmd:          cmd,
		stderrPath:   stderrPath,
		done:         make(chan struct{}),
	}
	go func() {
		c.waitErr = cmd.Wait()
		_ = stderr.Close()
		close(c.done)
	}()

	if err := c.awaitReady(healthPort); err != nil {
		_ = c.Stop()
		return nil, err
	}
	return c, nil
}

// awaitReady polls the health_check extension until it reports 200, the
// process exits, or the timeout elapses.
func (c *Collector) awaitReady(healthPort int) error {
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/", healthPort)
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(15 * time.Second)

	for time.Now().Before(deadline) {
		select {
		case <-c.done:
			return fmt.Errorf("collector exited during startup: %w\n%s", c.waitErr, c.stderrTail())
		default:
		}

		resp, err := getHealth(client, healthURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("collector not ready within timeout\n%s", c.stderrTail())
}

// getHealth issues a single health check request bounded by the client's
// timeout.
func getHealth(client *http.Client, url string) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), client.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

// Stop terminates the collector and waits for it to exit.
func (c *Collector) Stop() error {
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	<-c.done
	if c.stderrPath != "" {
		_ = os.RemoveAll(filepath.Dir(c.stderrPath))
	}
	return nil
}

// stderrTail returns the collector's captured stderr for diagnostics.
func (c *Collector) stderrTail() string {
	b, err := os.ReadFile(c.stderrPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func renderConfig(config string, params configParams) (string, error) {
	tmpl, err := template.New("collector").Parse(config)
	if err != nil {
		return "", fmt.Errorf("parse collector config template: %w", err)
	}
	var sb strings.Builder
	if err := tmpl.Execute(&sb, params); err != nil {
		return "", fmt.Errorf("render collector config: %w", err)
	}
	return sb.String(), nil
}

// freePort returns a loopback TCP port that was free at the time of the call.
// There is an inherent race between closing the probe listener and the
// collector binding the port, but it is small and acceptable for a test
// harness.
func freePort() (int, error) {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}
