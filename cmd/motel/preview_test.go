package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrewh/motel/pkg/synth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestPreviewCommand(t *testing.T) {
	t.Parallel()

	t.Run("produces SVG to stdout", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)

		root := rootCmd()
		root.SetArgs([]string{"preview", "--duration", "30s", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(out.String(), "<svg"))
		assert.Contains(t, out.String(), "</svg>")
	})

	t.Run("produces SVG to file", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, validConfig)
		outFile := filepath.Join(t.TempDir(), "preview.svg")

		root := rootCmd()
		root.SetArgs([]string{"preview", "--duration", "30s", "-o", outFile, path})

		err := root.Execute()
		require.NoError(t, err)

		data, err := os.ReadFile(outFile) //nolint:gosec // test reads output it wrote to a temporary directory
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(string(data), "<svg"))
	})

	t.Run("produces a standalone HTML report", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, `
version: 1
services:
  api:
    resource_attributes:
      deployment.environment: preview
    metrics:
      - name: api.requests
        type: counter
    logs:
      - severity: INFO
        body: handled request
      - severity: WARN
        body: slow request
        condition: slow
    operations:
      request:
        duration: 10ms
        calls:
          - target: database.query
            probability: 0.5
  database:
    operations:
      query:
        duration: 5ms
  cache:
    operations:
      get:
        duration: 1ms
traffic:
  rate: 50/s
scenarios:
  - name: fallback
    at: +3s
    duration: 4s
    override:
      api.request:
        remove_calls:
          - database.query
        add_calls:
          - target: cache.get
`)
		root := rootCmd()
		root.SetArgs([]string{"preview", "--format", "html", "--duration", "8s", "--slow-threshold", "1ms", path})
		var out bytes.Buffer
		root.SetOut(&out)
		require.NoError(t, root.Execute())
		document := out.String()
		assert.True(t, strings.HasPrefix(document, "<!doctype html>"))
		assert.Contains(t, document, "Service map")
		assert.Contains(t, document, "api.request removes database.query")
		assert.Contains(t, document, "api.request adds cache.get")
		assert.Contains(t, document, "database.query · 50%")
		assert.Contains(t, document, `class="edge added"`)
		assert.Contains(t, document, "<svg")
		assert.NotContains(t, document, "<script")
		assert.Contains(t, document, "Captured run")
		assert.Contains(t, document, "api.requests")
		assert.Contains(t, document, "handled request")
		start := strings.Index(document, "<pre>")
		end := strings.Index(document, "</pre>")
		require.Greater(t, start, 0)
		require.Greater(t, end, start)
		var capture previewCapture
		require.NoError(t, json.Unmarshal([]byte(html.UnescapeString(document[start+len("<pre>"):end])), &capture))
		assert.Positive(t, capture.Stats.Traces)
		assert.NotEmpty(t, capture.Spans)
		assert.NotEmpty(t, capture.Metrics)
		assert.NotEmpty(t, capture.Logs)
		assert.Equal(t, "1ms", capture.SlowThreshold)
		wantResource := previewAttribute{Type: "STRING", Value: "preview"}
		var apiSpans, apiMetrics, apiLogs int
		for _, span := range capture.Spans {
			if span.Service == "api" {
				apiSpans++
				assert.Equal(t, wantResource, span.Resource["deployment.environment"])
			}
		}
		for _, metric := range capture.Metrics {
			if metric.Service == "api" {
				apiMetrics++
				assert.Equal(t, wantResource, metric.Resource["deployment.environment"])
			}
		}
		var slowLogs int
		for _, record := range capture.Logs {
			if record.Service == "api" {
				apiLogs++
				assert.Equal(t, wantResource, record.Resource["deployment.environment"])
			}
			if record.Body == "slow request" {
				slowLogs++
			}
		}
		assert.Positive(t, apiSpans)
		assert.Positive(t, apiMetrics)
		assert.Positive(t, apiLogs)
		assert.Positive(t, slowLogs)
	})

	t.Run("renders a low traffic capture", func(t *testing.T) {
		t.Parallel()
		path := writeTestConfig(t, `
version: 1
services:
  api:
    operations:
      request:
        duration: 1ms
traffic:
  rate: 1/m
`)
		root := rootCmd()
		root.SetArgs([]string{"preview", "--format", "html", "--run-duration", "100ms", path})
		var out bytes.Buffer
		root.SetOut(&out)
		require.NoError(t, root.Execute())
		assert.Contains(t, out.String(), "Captured run")
	})

	t.Run("rejects unknown format", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"preview", "--format", "pdf", "ignored.yaml"})
		err := root.Execute()
		require.ErrorContains(t, err, "unsupported preview format")
	})

	t.Run("rejects invalid HTML run options", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{
			{"preview", "--format", "html", "--run-duration", "11s", "ignored.yaml"},
			{"preview", "--format", "html", "--max-traces", "201", "ignored.yaml"},
			{"preview", "--format", "html", "--slow-threshold", "-1s", "ignored.yaml"},
		} {
			root := rootCmd()
			root.SetArgs(args)
			err := root.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "must")
		}
	})

	t.Run("missing config file", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"preview", "/nonexistent.yaml"})

		err := root.Execute()
		require.Error(t, err)
	})

	t.Run("no args shows error", func(t *testing.T) {
		t.Parallel()
		root := rootCmd()
		root.SetArgs([]string{"preview"})

		err := root.Execute()
		require.Error(t, err)
	})

	t.Run("with scenarios", func(t *testing.T) {
		t.Parallel()
		cfg := `
version: 1
services:
  svc:
    operations:
      op:
        duration: 10ms
traffic:
  rate: 100/s
scenarios:
  - name: spike
    at: +30s
    duration: 10s
    traffic:
      rate: 500/s
      pattern: uniform
`
		path := writeTestConfig(t, cfg)
		root := rootCmd()
		root.SetArgs([]string{"preview", "--duration", "1m", path})
		var out bytes.Buffer
		root.SetOut(&out)

		err := root.Execute()
		require.NoError(t, err)
		assert.Contains(t, out.String(), "spike")
		assert.Contains(t, out.String(), "scenario-rect")
	})
}

func TestInferDuration(t *testing.T) {
	t.Parallel()

	t.Run("no scenarios returns default", func(t *testing.T) {
		t.Parallel()
		got := inferDuration(nil)
		assert.Equal(t, defaultPreviewDuration, got)
	})

	t.Run("uses latest scenario end with buffer", func(t *testing.T) {
		t.Parallel()
		scenarios := []synth.Scenario{
			{Name: "a", Start: 10 * time.Second, End: 30 * time.Second},
			{Name: "b", Start: 1 * time.Minute, End: 2 * time.Minute},
		}
		got := inferDuration(scenarios)
		twoMin := 2 * time.Minute
		expected := time.Duration(float64(twoMin) * 1.1)
		assert.Equal(t, expected, got)
	})
}

func TestSampleInterval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		duration time.Duration
		expected time.Duration
	}{
		{5 * time.Minute, time.Second},
		{10 * time.Minute, time.Second},
		{15 * time.Minute, 2 * time.Second},
		{31 * time.Minute, 5 * time.Second},
	}

	for _, tt := range tests {
		t.Run(tt.duration.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, sampleInterval(tt.duration))
		})
	}
}

func TestFormatRate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		rate     float64
		expected string
	}{
		{0, "0"},
		{100, "100"},
		{999, "999"},
		{1000, "1k"},
		{5500, "6k"},
		{12.5, "12.5"},
	}

	for _, tt := range tests {
		t.Run(tt.expected, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, formatRate(tt.rate))
		})
	}
}

func TestFormatElapsed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		d        time.Duration
		expected string
	}{
		{0, "0"},
		{30 * time.Second, "30s"},
		{time.Minute, "1m"},
		{90 * time.Second, "1m30s"},
		{5 * time.Minute, "5m"},
	}

	for _, tt := range tests {
		t.Run(tt.expected, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, formatElapsed(tt.d))
		})
	}
}

func TestSampleRates(t *testing.T) {
	t.Parallel()

	t.Run("uniform traffic without scenarios", func(t *testing.T) {
		t.Parallel()
		cfg := synth.TrafficConfig{Rate: "100/s", Pattern: "uniform"}
		traffic, err := synth.NewTrafficPattern(cfg)
		require.NoError(t, err)

		samples := sampleRates(traffic, nil, 5*time.Second)
		assert.Equal(t, 6, len(samples)) // 0s, 1s, 2s, 3s, 4s, 5s
		for _, s := range samples {
			assert.Equal(t, 100.0, s.Rate)
		}
	})

	t.Run("scenario overrides traffic", func(t *testing.T) {
		t.Parallel()
		baseCfg := synth.TrafficConfig{Rate: "100/s", Pattern: "uniform"}
		traffic, err := synth.NewTrafficPattern(baseCfg)
		require.NoError(t, err)

		scenarioCfg := synth.TrafficConfig{Rate: "500/s", Pattern: "uniform"}
		scenarioTraffic, err := synth.NewTrafficPattern(scenarioCfg)
		require.NoError(t, err)

		scenarios := []synth.Scenario{
			{
				Name:    "spike",
				Start:   2 * time.Second,
				End:     4 * time.Second,
				Traffic: scenarioTraffic,
			},
		}

		samples := sampleRates(traffic, scenarios, 5*time.Second)
		assert.Equal(t, 100.0, samples[0].Rate) // 0s — base
		assert.Equal(t, 100.0, samples[1].Rate) // 1s — base
		assert.Equal(t, 500.0, samples[2].Rate) // 2s — scenario
		assert.Equal(t, 500.0, samples[3].Rate) // 3s — scenario
		assert.Equal(t, 100.0, samples[4].Rate) // 4s — back to base (end is exclusive)
		assert.Equal(t, 100.0, samples[5].Rate) // 5s — base
	})
}

func TestRenderSVG(t *testing.T) {
	t.Parallel()

	t.Run("empty samples returns error", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		err := renderSVG(&buf, nil, nil, "test")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no samples")
	})

	t.Run("renders valid SVG", func(t *testing.T) {
		t.Parallel()
		samples := []rateSample{
			{Elapsed: 0, Rate: 100},
			{Elapsed: time.Second, Rate: 200},
			{Elapsed: 2 * time.Second, Rate: 150},
		}
		var buf bytes.Buffer
		err := renderSVG(&buf, samples, nil, "test.yaml")
		require.NoError(t, err)

		svg := buf.String()
		assert.True(t, strings.HasPrefix(svg, "<svg"))
		assert.Contains(t, svg, "test.yaml")
		assert.Contains(t, svg, "polyline")
		assert.Contains(t, svg, "traces/s")
		assert.Contains(t, svg, "elapsed time")
	})

	t.Run("escapes XML in title", func(t *testing.T) {
		t.Parallel()
		samples := []rateSample{{Elapsed: 0, Rate: 100}}
		var buf bytes.Buffer
		err := renderSVG(&buf, samples, nil, "test<>&.yaml")
		require.NoError(t, err)
		assert.Contains(t, buf.String(), "test&lt;&gt;&amp;.yaml")
	})

	t.Run("scenario labels are staggered vertically", func(t *testing.T) {
		t.Parallel()
		samples := []rateSample{
			{Elapsed: 0, Rate: 100},
			{Elapsed: 10 * time.Second, Rate: 100},
		}
		scenarioCfg := synth.TrafficConfig{Rate: "500/s", Pattern: "uniform"}
		scenarioTraffic, err := synth.NewTrafficPattern(scenarioCfg)
		require.NoError(t, err)

		scenarios := []synth.Scenario{
			{Name: "alpha", Start: 1 * time.Second, End: 5 * time.Second, Traffic: scenarioTraffic},
			{Name: "beta", Start: 2 * time.Second, End: 6 * time.Second, Traffic: scenarioTraffic},
		}
		var buf bytes.Buffer
		err = renderSVG(&buf, samples, scenarios, "test.yaml")
		require.NoError(t, err)

		svg := buf.String()
		assert.Contains(t, svg, "alpha")
		assert.Contains(t, svg, "beta")

		// Labels should have different y positions (staggered by 12px each)
		alphaY := fmt.Sprintf(`y="%d"`, marginTop+12)
		betaY := fmt.Sprintf(`y="%d"`, marginTop+12+12)
		assert.Contains(t, svg, alphaY)
		assert.Contains(t, svg, betaY)
	})

	t.Run("scenario labels render after rate line", func(t *testing.T) {
		t.Parallel()
		samples := []rateSample{
			{Elapsed: 0, Rate: 100},
			{Elapsed: 10 * time.Second, Rate: 100},
		}
		scenarioCfg := synth.TrafficConfig{Rate: "500/s", Pattern: "uniform"}
		scenarioTraffic, err := synth.NewTrafficPattern(scenarioCfg)
		require.NoError(t, err)

		scenarios := []synth.Scenario{
			{Name: "spike", Start: 1 * time.Second, End: 5 * time.Second, Traffic: scenarioTraffic},
		}
		var buf bytes.Buffer
		err = renderSVG(&buf, samples, scenarios, "test.yaml")
		require.NoError(t, err)

		svg := buf.String()
		polylineIdx := strings.Index(svg, "rate-line")
		labelIdx := strings.Index(svg, "spike")
		assert.Greater(t, labelIdx, polylineIdx, "scenario label should appear after polyline in SVG")
	})
}

func TestPreviewHTMLEscapesTopologyText(t *testing.T) {
	t.Parallel()
	service := &synth.Service{Name: "<script>alert(1)</script>"}
	op := &synth.Operation{Service: service, Name: "request", Ref: service.Name + ".request"}
	service.Operations = map[string]*synth.Operation{"request": op}
	topo := &synth.Topology{Services: map[string]*synth.Service{service.Name: service}, Roots: []*synth.Operation{op}}
	cfg := &synth.Config{}
	samples := []rateSample{{Elapsed: 0, Rate: 1}, {Elapsed: time.Second, Rate: 1}}
	var out bytes.Buffer
	require.NoError(t, renderPreviewHTML(&out, "<unsafe>", cfg, topo, samples, nil, nil))
	assert.NotContains(t, out.String(), "<script>alert(1)</script>")
	assert.Contains(t, out.String(), "&lt;script&gt;alert(1)&lt;/script&gt;")
	assert.Contains(t, out.String(), "&lt;unsafe&gt;")
}

func TestPreviewCapturePreservesAttributeTypes(t *testing.T) {
	t.Parallel()
	attrs := spanAttributes([]attribute.KeyValue{
		attribute.String("method", "GET"),
		attribute.Int64("bytes", 128),
		attribute.Bool("cached", false),
		attribute.Float64("ratio", 1.25),
	})
	assert.Equal(t, previewAttribute{Type: "STRING", Value: "GET"}, attrs["method"])
	assert.Equal(t, previewAttribute{Type: "INT64", Value: int64(128)}, attrs["bytes"])
	assert.Equal(t, previewAttribute{Type: "BOOL", Value: false}, attrs["cached"])
	assert.Equal(t, previewAttribute{Type: "FLOAT64", Value: 1.25}, attrs["ratio"])
}

func TestPreviewCapturePreservesSubMillisecondTiming(t *testing.T) {
	t.Parallel()
	exporter := &previewSpanExporter{}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sdktrace.NewSimpleSpanProcessor(exporter)))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	start := time.Unix(1_700_000_000, 123_456_789)
	parentCtx, parent := provider.Tracer("test").Start(context.Background(), "parent", trace.WithTimestamp(start))
	_, child := provider.Tracer("test").Start(parentCtx, "child", trace.WithTimestamp(start.Add(500*time.Nanosecond)))
	child.End(trace.WithTimestamp(start.Add(time.Microsecond)))
	parent.End(trace.WithTimestamp(start.Add(1500 * time.Nanosecond)))
	spans, dropped := exporter.Records()
	require.Zero(t, dropped)
	require.Len(t, spans, 2)
	var childSpan previewSpan
	for _, span := range spans {
		if span.Name == "child" {
			childSpan = span
		}
	}
	assert.InDelta(t, 0.0005, childSpan.DurationMs, 0.0000001)
	report, err := preparePreviewRunReport(&previewCapture{Spans: spans})
	require.NoError(t, err)
	require.Len(t, report.Traces, 1)
	for _, row := range report.Traces[0].Spans {
		if row.Name == "child" {
			assert.InDelta(t, 0.0005, row.StartMs, 0.0000001)
			assert.Equal(t, "0.0005", row.StartLabel)
			assert.Equal(t, "0.0005", row.DurationLabel)
		}
	}
}

func TestPreviewMetricSumKinds(t *testing.T) {
	t.Parallel()
	metrics := metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{
		{Name: "requests", Data: metricdata.Sum[int64]{IsMonotonic: true, Temporality: metricdata.CumulativeTemporality, DataPoints: []metricdata.DataPoint[int64]{{Value: 4}}}},
		{Name: "active", Data: metricdata.Sum[int64]{IsMonotonic: false, Temporality: metricdata.DeltaTemporality, DataPoints: []metricdata.DataPoint[int64]{{Value: 2}}}},
	}}}}
	records := previewMetricRecords(metrics, 2)
	require.Len(t, records, 2)
	assert.Equal(t, "counter", records[0].Type)
	assert.Equal(t, "CumulativeTemporality", records[0].Temporality)
	assert.Equal(t, "up-down counter", records[1].Type)
	assert.Equal(t, "DeltaTemporality", records[1].Temporality)
}

func TestPreviewReportsDroppedLogs(t *testing.T) {
	t.Parallel()
	exporter := &previewLogExporter{}
	records := make([]sdklog.Record, maxPreviewLogs+3)
	require.NoError(t, exporter.Export(context.Background(), records))
	logs, dropped := exporter.Records()
	require.Len(t, logs, maxPreviewLogs)
	assert.Equal(t, 3, dropped)
	report, err := preparePreviewRunReport(&previewCapture{Stats: &synth.Stats{}, Logs: logs, DroppedLogs: dropped})
	require.NoError(t, err)
	assert.Equal(t, 3, report.DroppedLogs)
	assert.Contains(t, report.RawJSON, `"dropped_logs": 3`)
	var out bytes.Buffer
	require.NoError(t, previewHTMLTemplate.Execute(&out, previewReport{Run: report}))
	assert.Contains(t, out.String(), "3 omitted by the capture limit")
}

// TestCapturePreviewHonoursRunDuration times capturePreview alone so CLI
// setup cost, which grows sharply under the race detector, is not measured.
// A 1/m rate would otherwise block until the next arrival.
func TestCapturePreviewHonoursRunDuration(t *testing.T) {
	t.Parallel()

	const (
		runDuration = 100 * time.Millisecond
		budget      = 1500 * time.Millisecond
	)
	cfg, err := synth.ParseConfig([]byte(`
version: 1
services:
  api:
    operations:
      request:
        duration: 1ms
traffic:
  rate: 1/m
`))
	require.NoError(t, err)
	topo, err := synth.BuildTopology(cfg)
	require.NoError(t, err)
	traffic, err := synth.NewTrafficPattern(cfg.Traffic)
	require.NoError(t, err)

	started := time.Now()
	_, err = capturePreview(context.Background(), topo, traffic, nil, previewRunOptions{duration: runDuration, seed: 1, maxTraces: 10})
	require.NoError(t, err)
	assert.Less(t, time.Since(started), budget)
}

func TestCapturePreviewCancelledContext(t *testing.T) {
	t.Parallel()

	const budget = 500 * time.Millisecond
	cfg, err := synth.ParseConfig([]byte(`
version: 1
services:
  api:
    operations:
      request:
        duration: 1ms
traffic:
  rate: 100/s
`))
	require.NoError(t, err)
	topo, err := synth.BuildTopology(cfg)
	require.NoError(t, err)
	traffic, err := synth.NewTrafficPattern(cfg.Traffic)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	capture, err := capturePreview(ctx, topo, traffic, nil, previewRunOptions{duration: 10 * time.Second, seed: 1, maxTraces: 10})
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, capture)
	assert.Less(t, time.Since(started), budget)

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	started = time.Now()
	capture, err = capturePreview(ctx, topo, traffic, nil, previewRunOptions{duration: 10 * time.Second, seed: 1, maxTraces: 200})
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, capture)
	assert.Less(t, time.Since(started), budget, "cancelling mid-run must stop the 10s simulation")
}
