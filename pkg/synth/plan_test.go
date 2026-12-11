// Tests for planTrace: verifies that planned spans match walkTrace output
package synth

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

func TestPlanTraceBasic(t *testing.T) {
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

	engine, _, _ := newTestEngine(t, cfg)

	rootOp := engine.Topology.Roots[0]
	now := time.Now()
	var stats Stats
	var plans []SpanPlan
	spanCount := 0

	engine.Rng = rand.New(rand.NewPCG(42, 0))
	endTime, isError := engine.planTrace(rootOp, nil, -1, now, 0, nil, nil, &stats, &plans, &spanCount, DefaultMaxSpansPerTrace, false, false)

	require.Len(t, plans, 2)

	root := plans[0]
	child := plans[1]

	assert.Equal(t, "gateway", root.Service)
	assert.Equal(t, "GET /users", root.Operation)
	assert.Equal(t, -1, root.ParentIndex)
	assert.Equal(t, 0, root.Index)
	assert.Equal(t, trace.SpanKindServer, root.Kind)

	assert.Equal(t, "backend", child.Service)
	assert.Equal(t, "list", child.Operation)
	assert.Equal(t, 0, child.ParentIndex)
	assert.Equal(t, 1, child.Index)
	assert.Equal(t, trace.SpanKindClient, child.Kind)

	assert.False(t, child.StartTime.Before(root.StartTime))
	assert.False(t, root.EndTime.Before(child.EndTime))
	assert.Equal(t, endTime, root.EndTime)
	assert.Equal(t, root.IsError, isError)
}

func TestPlanTraceMatchesWalkTrace(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []ServiceConfig{
			{
				Name: "gateway",
				Operations: []OperationConfig{{
					Name:      "GET /users",
					Duration:  "30ms +/- 10ms",
					ErrorRate: "0.1",
					Calls: []CallConfig{
						{Target: "backend.list"},
						{Target: "cache.lookup"},
					},
				}},
			},
			{
				Name: "backend",
				Operations: []OperationConfig{{
					Name:     "list",
					Duration: "20ms +/- 5ms",
					Calls:    []CallConfig{{Target: "db.query"}},
				}},
			},
			{
				Name: "cache",
				Operations: []OperationConfig{{
					Name:     "lookup",
					Duration: "2ms +/- 1ms",
				}},
			},
			{
				Name: "db",
				Operations: []OperationConfig{{
					Name:     "query",
					Duration: "10ms +/- 3ms",
				}},
			},
		},
		Traffic: TrafficConfig{Rate: "100/s"},
	}

	seed := [2]uint64{99, 7}
	now := time.Now()

	// Run planTrace
	planEngine, _, _ := newTestEngine(t, cfg)
	planEngine.Rng = rand.New(rand.NewPCG(seed[0], seed[1]))
	var planStats Stats
	var plans []SpanPlan
	planSpanCount := 0
	planEnd, planErr := planEngine.planTrace(
		planEngine.Topology.Roots[0], nil, -1, now, 0, nil, nil,
		&planStats, &plans, &planSpanCount, DefaultMaxSpansPerTrace, false, false,
	)

	// Run walkTrace with the same seed
	walkEngine, exporter, tp := newTestEngine(t, cfg)
	walkEngine.Rng = rand.New(rand.NewPCG(seed[0], seed[1]))
	var walkStats Stats
	walkSpanCount := 0
	walkEnd, walkErr := walkEngine.walkTrace(
		context.Background(), walkEngine.Topology.Roots[0], nil, now, 0, nil, nil,
		&walkStats, &walkSpanCount, DefaultMaxSpansPerTrace, false, false,
	)
	require.NoError(t, tp.ForceFlush(context.Background()))

	spans := exporter.GetSpans()

	assert.Equal(t, walkEnd, planEnd, "end times must match")
	assert.Equal(t, walkErr, planErr, "error states must match")
	require.Len(t, plans, len(spans), "plan count must match span count")

	// The OTel exporter records spans in End order (post-order), while planTrace
	// appends in Start order (pre-order). Match by start time instead of index.
	type spanKey struct {
		Name      string
		StartTime time.Time
	}
	spanByKey := make(map[spanKey]int, len(spans))
	for i, s := range spans {
		spanByKey[spanKey{s.Name, s.StartTime}] = i
	}
	for _, plan := range plans {
		key := spanKey{plan.Operation, plan.StartTime}
		si, ok := spanByKey[key]
		require.True(t, ok, "plan %s@%v not found in exporter spans", plan.Operation, plan.StartTime)
		s := spans[si]
		assert.Equal(t, s.EndTime, plan.EndTime, "%s end time", plan.Operation)
		assert.Equal(t, s.SpanKind, plan.Kind, "%s kind", plan.Operation)
	}
}

func TestPlanTraceSpanLimit(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []ServiceConfig{
			{
				Name: "gateway",
				Operations: []OperationConfig{{
					Name:     "GET /users",
					Duration: "10ms",
					Calls:    []CallConfig{{Target: "backend.op"}},
				}},
			},
			{
				Name: "backend",
				Operations: []OperationConfig{{
					Name:     "op",
					Duration: "5ms",
					Calls:    []CallConfig{{Target: "db.query"}},
				}},
			},
			{
				Name: "db",
				Operations: []OperationConfig{{
					Name:     "query",
					Duration: "2ms",
				}},
			},
		},
		Traffic: TrafficConfig{Rate: "100/s"},
	}

	engine, _, _ := newTestEngine(t, cfg)
	var stats Stats
	var plans []SpanPlan
	spanCount := 0

	engine.planTrace(engine.Topology.Roots[0], nil, -1, time.Now(), 0, nil, nil,
		&stats, &plans, &spanCount, 2, false, false)

	assert.Equal(t, 2, len(plans), "should stop at span limit")
}

func TestPlanTraceRejection(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []ServiceConfig{{
			Name: "svc",
			Operations: []OperationConfig{{
				Name:       "op",
				Duration:   "10ms",
				QueueDepth: 1,
			}},
		}},
		Traffic: TrafficConfig{Rate: "100/s"},
	}

	engine, _, _ := newTestEngine(t, cfg)
	engine.State = NewSimulationState(engine.Topology)

	rootOp := engine.Topology.Roots[0]

	// First call succeeds and fills the queue
	var stats1 Stats
	var plans1 []SpanPlan
	sc1 := 0
	engine.planTrace(rootOp, nil, -1, time.Now(), 0, nil, nil, &stats1, &plans1, &sc1, DefaultMaxSpansPerTrace, false, false)

	// Manually bump active requests to trigger queue full
	opState := engine.State.Get(rootOp.Ref)
	opState.ActiveRequests = 1

	var stats2 Stats
	var plans2 []SpanPlan
	sc2 := 0
	engine.planTrace(rootOp, nil, -1, time.Now(), time.Second, nil, nil, &stats2, &plans2, &sc2, DefaultMaxSpansPerTrace, false, false)

	require.Len(t, plans2, 1)
	assert.True(t, plans2[0].Rejected)
	assert.Equal(t, ReasonQueueFull, plans2[0].RejectionReason)
	assert.True(t, plans2[0].IsError)
	assert.Equal(t, int64(1), stats2.QueueRejections)
}

func TestPlanTraceSequentialCalls(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []ServiceConfig{
			{
				Name: "gateway",
				Operations: []OperationConfig{{
					Name:      "request",
					Duration:  "10ms",
					CallStyle: "sequential",
					Calls: []CallConfig{
						{Target: "svc-a.op"},
						{Target: "svc-b.op"},
					},
				}},
			},
			{Name: "svc-a", Operations: []OperationConfig{{Name: "op", Duration: "5ms"}}},
			{Name: "svc-b", Operations: []OperationConfig{{Name: "op", Duration: "5ms"}}},
		},
		Traffic: TrafficConfig{Rate: "100/s"},
	}

	seed := [2]uint64{123, 456}
	now := time.Now()

	// Plan path
	planEngine, _, _ := newTestEngine(t, cfg)
	planEngine.Rng = rand.New(rand.NewPCG(seed[0], seed[1]))
	var planStats Stats
	var plans []SpanPlan
	psc := 0
	planEngine.planTrace(planEngine.Topology.Roots[0], nil, -1, now, 0, nil, nil,
		&planStats, &plans, &psc, DefaultMaxSpansPerTrace, false, false)

	// Walk path with same seed
	walkEngine, exporter, tp := newTestEngine(t, cfg)
	walkEngine.Rng = rand.New(rand.NewPCG(seed[0], seed[1]))
	var walkStats Stats
	wsc := 0
	walkEngine.walkTrace(context.Background(), walkEngine.Topology.Roots[0], nil, now, 0, nil, nil,
		&walkStats, &wsc, DefaultMaxSpansPerTrace, false, false)
	require.NoError(t, tp.ForceFlush(context.Background()))

	spans := exporter.GetSpans()
	require.Len(t, plans, len(spans))

	// In sequential mode, svc-b should start after svc-a ends
	var svcA, svcB *SpanPlan
	for i := range plans {
		if plans[i].Service == "svc-a" {
			svcA = &plans[i]
		}
		if plans[i].Service == "svc-b" {
			svcB = &plans[i]
		}
	}
	require.NotNil(t, svcA)
	require.NotNil(t, svcB)
	assert.False(t, svcB.StartTime.Before(svcA.EndTime),
		"sequential: svc-b should start at or after svc-a ends")
}

func TestPlanTraceRetries(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []ServiceConfig{
			{
				Name: "caller",
				Operations: []OperationConfig{{
					Name:     "request",
					Duration: "10ms",
					Calls: []CallConfig{{
						Target:       "callee.op",
						Retries:      2,
						RetryBackoff: "5ms",
					}},
				}},
			},
			{
				Name: "callee",
				Operations: []OperationConfig{{
					Name:      "op",
					Duration:  "5ms",
					ErrorRate: "1.0",
				}},
			},
		},
		Traffic: TrafficConfig{Rate: "100/s"},
	}

	seed := [2]uint64{77, 88}
	now := time.Now()

	// Plan
	planEngine, _, _ := newTestEngine(t, cfg)
	planEngine.Rng = rand.New(rand.NewPCG(seed[0], seed[1]))
	var planStats Stats
	var plans []SpanPlan
	psc := 0
	planEngine.planTrace(planEngine.Topology.Roots[0], nil, -1, now, 0, nil, nil,
		&planStats, &plans, &psc, DefaultMaxSpansPerTrace, false, false)

	// Walk
	walkEngine, exporter, tp := newTestEngine(t, cfg)
	walkEngine.Rng = rand.New(rand.NewPCG(seed[0], seed[1]))
	var walkStats Stats
	wsc := 0
	walkEngine.walkTrace(context.Background(), walkEngine.Topology.Roots[0], nil, now, 0, nil, nil,
		&walkStats, &wsc, DefaultMaxSpansPerTrace, false, false)
	require.NoError(t, tp.ForceFlush(context.Background()))

	spans := exporter.GetSpans()
	require.Len(t, plans, len(spans), "should have same span count with retries")
	assert.Equal(t, walkStats.Retries, planStats.Retries, "retry counts must match")
}

func TestPlanTraceSpanLinkAttributes(t *testing.T) {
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
	engine, _, _ := newTestEngine(t, cfg)

	var consumerRoot *Operation
	for _, r := range engine.Topology.Roots {
		if r.Ref == "consumer.dequeue" {
			consumerRoot = r
		}
	}
	require.NotNil(t, consumerRoot)

	var plans []SpanPlan
	engine.planTrace(consumerRoot, nil, -1, time.Now(), 0, nil, nil, &Stats{}, &plans, new(int), DefaultMaxSpansPerTrace, false, false)

	require.Len(t, plans, 1)
	require.Len(t, plans[0].LinkRefs, 1)
	assert.Equal(t, "producer.enqueue", plans[0].LinkRefs[0].Ref)

	linkAttrs := make(map[string]attribute.Value)
	for _, kv := range plans[0].LinkRefs[0].Attributes {
		linkAttrs[string(kv.Key)] = kv.Value
	}
	assert.Equal(t, attribute.StringValue("msg-42"), linkAttrs["messaging.message.id"])
	assert.Equal(t, attribute.IntValue(7), linkAttrs["messaging.batch.message.index"])
}

// TestPlanTraceSameServiceSyncCallKind pins that plan mode assigns INTERNAL to
// same-service sync callees and CLIENT to cross-service sync callees, matching
// walkTrace. The topology is shared with TestSameServiceSyncCallSpanKindIsInternal.
func TestPlanTraceSameServiceSyncCallKind(t *testing.T) {
	t.Parallel()

	engine, _, _ := newTestEngine(t, sameServiceCallConfig())

	var plans []SpanPlan
	engine.planTrace(engine.Topology.Roots[0], nil, -1, time.Now(), 0, nil, nil, &Stats{}, &plans, new(int), DefaultMaxSpansPerTrace, false, false)

	require.Len(t, plans, 3)

	kinds := make(map[string]trace.SpanKind, len(plans))
	for _, p := range plans {
		kinds[p.Operation] = p.Kind
	}

	assert.Equal(t, trace.SpanKindServer, kinds["handle"], "root span should be SERVER")
	assert.Equal(t, trace.SpanKindInternal, kinds["validate"], "same-service sync callee should be INTERNAL")
	assert.Equal(t, trace.SpanKindClient, kinds["process"], "cross-service sync callee should be CLIENT")
}

// twoTierStateConfig builds a gateway->backend topology where backend has a
// queue depth of 1, so pre-filling its state forces a queue rejection.
func twoTierQueueConfig() *Config {
	return &Config{
		Services: []ServiceConfig{
			{
				Name: "gateway",
				Operations: []OperationConfig{{
					Name:     "request",
					Duration: "10ms",
					Calls:    []CallConfig{{Target: "backend.handle"}},
				}},
			},
			{
				Name: "backend",
				Operations: []OperationConfig{{
					Name:       "handle",
					Duration:   "5ms",
					QueueDepth: 1,
				}},
			},
		},
		Traffic: TrafficConfig{Rate: "10/s"},
	}
}

// TestRejectionSpanCountedOnce pins that a rejected operation consumes
// exactly one slot of the per-trace span limit on both engine paths.
// Previously the rejection helpers incremented spanCount a second time.
func TestRejectionSpanCountedOnce(t *testing.T) {
	t.Parallel()

	t.Run("walk path", func(t *testing.T) {
		t.Parallel()
		engine, exporter, tp := newTestEngine(t, twoTierQueueConfig())
		engine.State = NewSimulationState(engine.Topology)
		engine.State.Get("backend.handle").Enter() // queue now full

		spanCount := 0
		engine.walkTrace(context.Background(), engine.Topology.Roots[0], nil, time.Now(), 0, nil, nil, &Stats{}, &spanCount, DefaultMaxSpansPerTrace, false, false)
		require.NoError(t, tp.ForceFlush(context.Background()))

		assert.Equal(t, 2, spanCount, "root span plus one rejected span")
		assert.Len(t, exporter.GetSpans(), 2)
	})

	t.Run("plan path", func(t *testing.T) {
		t.Parallel()
		engine, _, _ := newTestEngine(t, twoTierQueueConfig())
		engine.State = NewSimulationState(engine.Topology)
		engine.State.Get("backend.handle").Enter()

		spanCount := 0
		var plans []SpanPlan
		engine.planTrace(engine.Topology.Roots[0], nil, -1, time.Now(), 0, nil, nil, &Stats{}, &plans, &spanCount, DefaultMaxSpansPerTrace, false, false)

		assert.Equal(t, 2, spanCount, "root span plus one rejected span")
		assert.Len(t, plans, 2, "span count matches planned spans")
	})
}

// TestPlanTraceAsyncConsumerKind pins that realtime planning marks async
// callees as CONSUMER spans, mirroring walkTrace.
func TestPlanTraceAsyncConsumerKind(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []ServiceConfig{
			{
				Name: "api",
				Operations: []OperationConfig{{
					Name:     "submit",
					Duration: "10ms",
					Calls:    []CallConfig{{Target: "queue.publish", Async: true}},
				}},
			},
			{
				Name: "queue",
				Operations: []OperationConfig{{
					Name:     "publish",
					Duration: "2ms",
				}},
			},
		},
		Traffic: TrafficConfig{Rate: "10/s"},
	}
	engine, _, _ := newTestEngine(t, cfg)

	var plans []SpanPlan
	engine.planTrace(engine.Topology.Roots[0], nil, -1, time.Now(), 0, nil, nil, &Stats{}, &plans, new(int), DefaultMaxSpansPerTrace, false, false)

	require.Len(t, plans, 2)
	byOp := map[string]SpanPlan{}
	for _, p := range plans {
		byOp[p.Operation] = p
	}
	assert.Equal(t, trace.SpanKindServer, byOp["submit"].Kind)
	assert.Equal(t, trace.SpanKindConsumer, byOp["publish"].Kind, "async callee is a CONSUMER span in realtime mode")
}

// TestPlanTraceProducerKind pins that realtime planning marks producer
// callees as PRODUCER spans, mirroring walkTrace.
func TestPlanTraceProducerKind(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []ServiceConfig{
			{
				Name: "api",
				Operations: []OperationConfig{{
					Name:     "submit",
					Duration: "10ms",
					Calls:    []CallConfig{{Target: "queue.publish", Producer: true}},
				}},
			},
			{
				Name: "queue",
				Operations: []OperationConfig{{
					Name:     "publish",
					Duration: "2ms",
				}},
			},
		},
		Traffic: TrafficConfig{Rate: "10/s"},
	}
	engine, _, _ := newTestEngine(t, cfg)

	var plans []SpanPlan
	engine.planTrace(engine.Topology.Roots[0], nil, -1, time.Now(), 0, nil, nil, &Stats{}, &plans, new(int), DefaultMaxSpansPerTrace, false, false)

	require.Len(t, plans, 2)
	byOp := map[string]SpanPlan{}
	for _, p := range plans {
		byOp[p.Operation] = p
	}
	assert.Equal(t, trace.SpanKindServer, byOp["submit"].Kind)
	assert.Equal(t, trace.SpanKindProducer, byOp["publish"].Kind, "producer callee is a PRODUCER span in realtime mode")
}

func TestTraceModesEventsAndLinks(t *testing.T) {
	for _, availability := range []string{"no registry", "unresolved", "resolved"} {
		t.Run(availability, func(t *testing.T) {
			cfg, err := LoadConfig("../../docs/examples/span-events.yaml")
			require.NoError(t, err)
			randomAttrs := map[string]AttributeValueConfig{"sample": {Range: []int64{1, 1000000}}}
			cfg.Services[0].Operations[0].Attributes = randomAttrs
			cfg.Services[0].Operations[0].ErrorRate = "0.4"
			cfg.Services[0].Operations[0].Events[0].Attributes = randomAttrs
			cfg.Services[0].Operations[0].Links = []LinkConfig{{Ref: "database.query", Attributes: randomAttrs}}
			walk, walkExporter, walkTP := newTestEngine(t, cfg)
			plan, planExporter, planTP := newTestEngine(t, cfg)
			sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}})
			for _, engine := range []*Engine{walk, plan} {
				engine.Rng = rand.New(rand.NewPCG(99, 7))
				if availability != "no registry" {
					engine.linkRegistry = newSpanContextRegistry(engine.Topology)
				}
				if availability == "resolved" {
					engine.linkRegistry.store("database.query", sc)
				}
			}
			start := time.Unix(1700000000, 0).UTC()
			walk.walkTrace(context.Background(), walk.Topology.Roots[0], nil, start, 0, nil, nil, &Stats{}, new(int), DefaultMaxSpansPerTrace, false, false)
			var plans []SpanPlan
			plan.planTrace(plan.Topology.Roots[0], nil, -1, start, 0, nil, nil, &Stats{}, &plans, new(int), DefaultMaxSpansPerTrace, false, false)
			emitTrace(context.Background(), plans, start, start, plan.Tracers, nil, &realtimeStats{}, plan.linkRegistry)
			require.NoError(t, walkTP.ForceFlush(context.Background()))
			require.NoError(t, planTP.ForceFlush(context.Background()))
			want, got := walkExporter.GetSpans(), planExporter.GetSpans()
			require.Len(t, got, len(want))
			for i := range want {
				assert.Equal(t, want[i].Name, got[i].Name)
				assert.Equal(t, want[i].StartTime, got[i].StartTime)
				assert.Equal(t, want[i].EndTime, got[i].EndTime)
				assert.ElementsMatch(t, want[i].Attributes, got[i].Attributes)
				assert.Equal(t, want[i].Events, got[i].Events)
				assert.Equal(t, want[i].Links, got[i].Links)
				assert.Equal(t, want[i].Status, got[i].Status)
			}
			assert.Equal(t, walk.Rng.Uint64(), plan.Rng.Uint64())
		})
	}
}

func TestRejectionObserverAttrsMatchAcrossModes(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Services: []ServiceConfig{{
			Name: "gateway",
			Operations: []OperationConfig{{
				Name:     "GET /users",
				Duration: "10ms",
				CircuitBreaker: &CircuitBreakerConfig{
					FailureThreshold: 1,
					Window:           "1s",
					Cooldown:         "1h",
				},
			}},
		}},
		Traffic: TrafficConfig{Rate: "10/s"},
	}

	openCircuit := func(e *Engine) {
		e.State = NewSimulationState(e.Topology)
		st := e.State.Get(e.Topology.Roots[0].Ref)
		require.NotNil(t, st)
		st.Circuit = CircuitOpen
	}

	now := time.Now()

	walkEngine, _, _ := newTestEngine(t, cfg)
	openCircuit(walkEngine)
	walkObs := &recordingObserver{}
	walkEngine.Observers = []SpanObserver{walkObs}
	var walkStats Stats
	walkSpanCount := 0
	walkEngine.walkTrace(
		context.Background(), walkEngine.Topology.Roots[0], nil, now, 0, nil, nil,
		&walkStats, &walkSpanCount, DefaultMaxSpansPerTrace, false, false,
	)

	planEngine, _, tp := newTestEngine(t, cfg)
	openCircuit(planEngine)
	var planStats Stats
	var plans []SpanPlan
	planSpanCount := 0
	planEngine.planTrace(
		planEngine.Topology.Roots[0], nil, -1, now, 0, nil, nil,
		&planStats, &plans, &planSpanCount, DefaultMaxSpansPerTrace, false, false,
	)
	planObs := &recordingObserver{}
	tracers := func(name string) trace.Tracer { return tp.Tracer(name) }
	emitTrace(context.Background(), plans, now, time.Now(), tracers, []SpanObserver{planObs}, &realtimeStats{}, nil)

	walkRecords := walkObs.get()
	planRecords := planObs.get()
	require.Len(t, walkRecords, 1)
	require.Len(t, planRecords, 1)

	want := rejectionObserverAttrs(ReasonCircuitOpen)
	assert.ElementsMatch(t, want, walkRecords[0].Attrs)
	assert.ElementsMatch(t, walkRecords[0].Attrs, planRecords[0].Attrs)
	assert.True(t, planRecords[0].IsError)
}
