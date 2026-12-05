// Tests for topology graph construction from config
// Validates reference resolution, root detection, and cycle detection
package synth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildTopology(t *testing.T) {
	t.Parallel()

	t.Run("simple two-service graph", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{
				{
					Name: "gateway",
					Operations: []OperationConfig{{
						Name:     "GET /users",
						Duration: "30ms +/- 10ms",
						Calls:    []CallConfig{{Target: "backend.list"}},
					}},
				},
				{
					Name: "backend",
					Operations: []OperationConfig{{
						Name:     "list",
						Duration: "20ms +/- 5ms",
					}},
				},
			},
			Traffic: TrafficConfig{Rate: "100/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)

		require.Len(t, topo.Services, 2)
		assert.Contains(t, topo.Services, "gateway")
		assert.Contains(t, topo.Services, "backend")

		// gateway.GET /users should call backend.list
		gatewayOp := topo.Services["gateway"].Operations["GET /users"]
		require.Len(t, gatewayOp.Calls, 1)
		assert.Equal(t, "list", gatewayOp.Calls[0].Operation.Name)
		assert.Equal(t, "backend", gatewayOp.Calls[0].Operation.Service.Name)

		// backend.list is a leaf
		backendOp := topo.Services["backend"].Operations["list"]
		assert.Empty(t, backendOp.Calls)
	})

	t.Run("detects roots automatically", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{
				{
					Name: "a",
					Operations: []OperationConfig{{
						Name:     "entry",
						Duration: "10ms",
						Calls:    []CallConfig{{Target: "b.work"}},
					}},
				},
				{
					Name: "b",
					Operations: []OperationConfig{{
						Name:     "work",
						Duration: "5ms",
					}},
				},
			},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		require.Len(t, topo.Roots, 1)
		assert.Equal(t, "entry", topo.Roots[0].Name)
		assert.Equal(t, "a", topo.Roots[0].Service.Name)
	})

	t.Run("multiple roots", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{
				{
					Name: "gateway",
					Operations: []OperationConfig{
						{Name: "GET /users", Duration: "10ms", Calls: []CallConfig{{Target: "backend.list"}}},
						{Name: "POST /orders", Duration: "20ms", Calls: []CallConfig{{Target: "backend.create"}}},
					},
				},
				{
					Name: "backend",
					Operations: []OperationConfig{
						{Name: "list", Duration: "5ms"},
						{Name: "create", Duration: "15ms"},
					},
				},
			},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		assert.Len(t, topo.Roots, 2)
	})

	t.Run("cycle detection", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{
				{
					Name: "a",
					Operations: []OperationConfig{{
						Name:     "op1",
						Duration: "10ms",
						Calls:    []CallConfig{{Target: "b.op2"}},
					}},
				},
				{
					Name: "b",
					Operations: []OperationConfig{{
						Name:     "op2",
						Duration: "10ms",
						Calls:    []CallConfig{{Target: "a.op1"}},
					}},
				},
			},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		_, err := BuildTopology(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cycle")
	})

	t.Run("preserves service attributes", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{{
				Name:       "svc",
				Attributes: map[string]string{"env": "prod"},
				Operations: []OperationConfig{{
					Name:     "op",
					Duration: "10ms",
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		assert.Equal(t, "prod", topo.Services["svc"].Attributes["env"])
	})

	t.Run("resolves operation attributes", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{{
					Name:     "op",
					Duration: "10ms",
					Attributes: map[string]AttributeValueConfig{
						"http.route": {Value: "/api/v1/users"},
						"status":     {Values: map[any]int{"200": 1}},
						"req.id":     {Sequence: "req-{n}"},
					},
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		op := topo.Services["svc"].Operations["op"]
		require.Len(t, op.Attributes, 3)
		assert.IsType(t, &StaticValue{}, op.Attributes.Get("http.route"))
		assert.IsType(t, &WeightedChoice{}, op.Attributes.Get("status"))
		assert.IsType(t, &SequenceValue{}, op.Attributes.Get("req.id"))
	})

	t.Run("resolves call_style", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{
					{Name: "parallel-op", Duration: "10ms", CallStyle: "parallel"},
					{Name: "sequential-op", Duration: "10ms", CallStyle: "sequential"},
					{Name: "default-op", Duration: "10ms"},
				},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		assert.Equal(t, "parallel", topo.Services["svc"].Operations["parallel-op"].CallStyle)
		assert.Equal(t, "sequential", topo.Services["svc"].Operations["sequential-op"].CallStyle)
		assert.Equal(t, "", topo.Services["svc"].Operations["default-op"].CallStyle)
	})

	t.Run("preserves error rate", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{{
					Name:      "op",
					Duration:  "10ms",
					ErrorRate: "5%",
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		assert.InDelta(t, 0.05, topo.Services["svc"].Operations["op"].ErrorRate, 0.001)
	})

	t.Run("domain resolves to generators", func(t *testing.T) {
		t.Parallel()
		resolver := func(domain string) map[string]AttributeGenerator {
			if domain == "http" {
				return map[string]AttributeGenerator{
					"http.method": &StaticValue{Value: "GET"},
					"http.route":  &StaticValue{Value: "/default"},
				}
			}
			return nil
		}
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{{
					Name:     "op",
					Domain:   "http",
					Duration: "10ms",
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg, resolver)
		require.NoError(t, err)
		op := topo.Services["svc"].Operations["op"]
		require.Len(t, op.Attributes, 2)
		assert.Equal(t, "GET", op.Attributes.Get("http.method").Generate(nil))
		assert.Equal(t, "/default", op.Attributes.Get("http.route").Generate(nil))
	})

	t.Run("user attributes override domain defaults", func(t *testing.T) {
		t.Parallel()
		resolver := func(domain string) map[string]AttributeGenerator {
			return map[string]AttributeGenerator{
				"http.route": &StaticValue{Value: "/default"},
			}
		}
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{{
					Name:     "op",
					Domain:   "http",
					Duration: "10ms",
					Attributes: map[string]AttributeValueConfig{
						"http.route": {Value: "/api/v1/users"},
					},
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg, resolver)
		require.NoError(t, err)
		op := topo.Services["svc"].Operations["op"]
		assert.Equal(t, "/api/v1/users", op.Attributes.Get("http.route").Generate(nil))
	})

	t.Run("domain with no resolver returns error", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{{
					Name:     "op",
					Domain:   "http",
					Duration: "10ms",
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		_, err := BuildTopology(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "domain")
		assert.Contains(t, err.Error(), "no domain resolver")
	})

	t.Run("unknown domain returns error", func(t *testing.T) {
		t.Parallel()
		resolver := func(domain string) map[string]AttributeGenerator {
			return nil
		}
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{{
					Name:     "op",
					Domain:   "nonexistent",
					Duration: "10ms",
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		_, err := BuildTopology(cfg, resolver)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "nonexistent")
	})

	t.Run("domain and user attributes merge", func(t *testing.T) {
		t.Parallel()
		resolver := func(domain string) map[string]AttributeGenerator {
			return map[string]AttributeGenerator{
				"http.method": &StaticValue{Value: "GET"},
			}
		}
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{{
					Name:     "op",
					Domain:   "http",
					Duration: "10ms",
					Attributes: map[string]AttributeValueConfig{
						"http.route": {Value: "/api/v1/users"},
					},
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg, resolver)
		require.NoError(t, err)
		op := topo.Services["svc"].Operations["op"]
		require.Len(t, op.Attributes, 2)
		assert.Equal(t, "GET", op.Attributes.Get("http.method").Generate(nil))
		assert.Equal(t, "/api/v1/users", op.Attributes.Get("http.route").Generate(nil))
	})

	t.Run("no domain ignores resolver", func(t *testing.T) {
		t.Parallel()
		called := false
		resolver := func(domain string) map[string]AttributeGenerator {
			called = true
			return nil
		}
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Operations: []OperationConfig{{
					Name:     "op",
					Duration: "10ms",
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg, resolver)
		require.NoError(t, err)
		assert.False(t, called)
		assert.Nil(t, topo.Services["svc"].Operations["op"].Attributes)
	})

	t.Run("resolves call timeout and retry", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{
				{
					Name: "svc",
					Operations: []OperationConfig{{
						Name:     "op",
						Duration: "10ms",
						Calls: []CallConfig{{
							Target:       "other.op",
							Timeout:      "100ms",
							Retries:      2,
							RetryBackoff: "50ms",
						}},
					}},
				},
				{
					Name: "other",
					Operations: []OperationConfig{{
						Name:     "op",
						Duration: "5ms",
					}},
				},
			},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		call := topo.Services["svc"].Operations["op"].Calls[0]
		assert.Equal(t, 100*time.Millisecond, call.Timeout)
		assert.Equal(t, 2, call.Retries)
		assert.Equal(t, 50*time.Millisecond, call.RetryBackoff)
	})

	t.Run("call without timeout or retry has zero values", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{
				{
					Name: "svc",
					Operations: []OperationConfig{{
						Name:     "op",
						Duration: "10ms",
						Calls:    []CallConfig{{Target: "other.op"}},
					}},
				},
				{
					Name: "other",
					Operations: []OperationConfig{{
						Name:     "op",
						Duration: "5ms",
					}},
				},
			},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		call := topo.Services["svc"].Operations["op"].Calls[0]
		assert.Zero(t, call.Timeout)
		assert.Zero(t, call.Retries)
		assert.Zero(t, call.RetryBackoff)
	})

	t.Run("resolves link refs to pointers", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{
				{
					Name: "producer",
					Operations: []OperationConfig{{
						Name:     "enqueue",
						Duration: "5ms",
					}},
				},
				{
					Name: "consumer",
					Operations: []OperationConfig{{
						Name:     "dequeue",
						Duration: "10ms",
						Links: []LinkConfig{{
							Ref: "producer.enqueue",
							Attributes: map[string]AttributeValueConfig{
								"messaging.message.id":          {Value: "msg-42"},
								"messaging.batch.message.index": {Value: 7},
							},
						}},
					}},
				},
			},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)

		consumerOp := topo.Services["consumer"].Operations["dequeue"]
		require.Len(t, consumerOp.Links, 1)
		assert.Equal(t, "enqueue", consumerOp.Links[0].Operation.Name)
		assert.Equal(t, "producer", consumerOp.Links[0].Operation.Service.Name)
		assert.Equal(t, "msg-42", consumerOp.Links[0].Attributes.Get("messaging.message.id").Generate(nil))
		assert.Equal(t, 7, consumerOp.Links[0].Attributes.Get("messaging.batch.message.index").Generate(nil))

		producerOp := topo.Services["producer"].Operations["enqueue"]
		assert.Empty(t, producerOp.Links)
	})
}

func TestBuildTopologyLogs(t *testing.T) {
	t.Parallel()

	t.Run("resolves service and operation logs", func(t *testing.T) {
		t.Parallel()
		p := 0.25
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "gateway",
				Logs: []LogConfig{{Severity: "info", Body: "handled"}},
				Operations: []OperationConfig{{
					Name:     "handle",
					Duration: "10ms",
					Logs: []LogConfig{{
						Severity:    "ERROR",
						Body:        "boom",
						Condition:   "error",
						Probability: &p,
						At:          "end",
						Delay:       "5ms",
						Attributes: map[string]AttributeValueConfig{
							"error.type": {Value: "TimeoutError"},
						},
					}},
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}

		topo, err := BuildTopology(cfg)
		require.NoError(t, err)

		svc := topo.Services["gateway"]
		require.Len(t, svc.Logs, 1)
		assert.Equal(t, "INFO", svc.Logs[0].Severity, "severity should be normalised to uppercase")
		assert.Equal(t, "handled", svc.Logs[0].Body)
		assert.InDelta(t, 1.0, svc.Logs[0].Probability, 1e-9, "probability defaults to 1")
		assert.False(t, svc.Logs[0].AtEnd)

		opLogs := svc.Operations["handle"].Logs
		require.Len(t, opLogs, 1)
		assert.Equal(t, "ERROR", opLogs[0].Severity)
		assert.Equal(t, "error", opLogs[0].Condition)
		assert.InDelta(t, 0.25, opLogs[0].Probability, 1e-9)
		assert.True(t, opLogs[0].AtEnd)
		assert.Equal(t, 5*time.Millisecond, opLogs[0].Delay)
		require.NotNil(t, opLogs[0].Attributes.Get("error.type"))
	})

	t.Run("rejects invalid delay", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{{
				Name: "svc",
				Logs: []LogConfig{{Severity: "INFO", Body: "b", Delay: "soon"}},
				Operations: []OperationConfig{{
					Name:     "op",
					Duration: "10ms",
				}},
			}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}
		_, err := BuildTopology(cfg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid delay")
	})
}

func TestBuildTopologyRejectsMalformedStateConfig(t *testing.T) {
	t.Parallel()

	validBackpressure := func() *BackpressureConfig {
		return &BackpressureConfig{LatencyThreshold: "50ms", DurationMultiplier: 2, ErrorRateAdd: "0.1"}
	}
	validBreaker := func() *CircuitBreakerConfig {
		return &CircuitBreakerConfig{FailureThreshold: 3, Window: "10s", Cooldown: "30s"}
	}

	tests := []struct {
		name    string
		mutate  func(*OperationConfig)
		wantErr string
	}{
		{"backpressure latency_threshold", func(o *OperationConfig) { o.Backpressure.LatencyThreshold = "soon" }, "backpressure: invalid latency_threshold"},
		{"backpressure missing latency_threshold", func(o *OperationConfig) { o.Backpressure.LatencyThreshold = "" }, "backpressure: invalid latency_threshold"},
		{"backpressure error_rate_add", func(o *OperationConfig) { o.Backpressure.ErrorRateAdd = "lots" }, "backpressure: invalid error_rate_add"},
		{"circuit_breaker window", func(o *OperationConfig) { o.CircuitBreaker.Window = "ages" }, "circuit_breaker: invalid window"},
		{"circuit_breaker cooldown", func(o *OperationConfig) { o.CircuitBreaker.Cooldown = "later" }, "circuit_breaker: invalid cooldown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			op := OperationConfig{
				Name:           "get",
				Duration:       "10ms",
				Backpressure:   validBackpressure(),
				CircuitBreaker: validBreaker(),
			}
			tt.mutate(&op)
			cfg := &Config{
				Services: []ServiceConfig{{Name: "api", Operations: []OperationConfig{op}}},
				Traffic:  TrafficConfig{Rate: "10/s"},
			}
			_, err := BuildTopology(cfg)
			require.Error(t, err)
			assert.Contains(t, err.Error(), `service "api" operation "get": `+tt.wantErr)
		})
	}

	t.Run("valid values build", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{
			Services: []ServiceConfig{{Name: "api", Operations: []OperationConfig{{
				Name: "get", Duration: "10ms", Backpressure: validBackpressure(), CircuitBreaker: validBreaker(),
			}}}},
			Traffic: TrafficConfig{Rate: "10/s"},
		}
		topo, err := BuildTopology(cfg)
		require.NoError(t, err)
		op := topo.Services["api"].Operations["get"]
		assert.Equal(t, 50*time.Millisecond, op.Backpressure.LatencyThreshold)
		assert.InDelta(t, 0.1, op.Backpressure.ErrorRateAdd, 1e-9)
		assert.Equal(t, 10*time.Second, op.CircuitBreaker.Window)
		assert.Equal(t, 30*time.Second, op.CircuitBreaker.Cooldown)
	})
}
