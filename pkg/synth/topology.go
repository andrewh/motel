// Topology graph construction from parsed YAML configuration
// Resolves string references to pointers, detects root operations and cycles
package synth

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Topology is the resolved service graph ready for simulation.
type Topology struct {
	Services map[string]*Service
	Roots    []*Operation
}

// MetricDefinition is a resolved metric instrument definition.
type MetricDefinition struct {
	Name       string
	Type       string
	Unit       string
	Value      *FloatDistribution
	Interval   time.Duration // emit on a timer instead of per span; zero = span-coupled
	Walk       time.Duration // mean-reversion timescale for gauge random walk; zero = independent samples
	Min        *float64      // optional lower bound for gauge values
	Max        *float64      // optional upper bound for gauge values
	ErrorsOnly bool
	Attributes Attributes
}

// LogDefinition is a resolved log record template.
type LogDefinition struct {
	Severity    string
	Body        string
	Condition   string
	Probability float64
	AtEnd       bool
	Delay       time.Duration
	Attributes  Attributes
}

// Service represents a resolved service node in the topology graph.
type Service struct {
	Name               string
	Operations         map[string]*Operation
	ResourceAttributes map[string]string
	Attributes         map[string]string
	Baggage            map[string]string
	Metrics            []MetricDefinition
	Logs               []LogDefinition
}

// ResolvedBackpressure holds parsed backpressure settings for an operation.
type ResolvedBackpressure struct {
	LatencyThreshold   time.Duration
	DurationMultiplier float64
	ErrorRateAdd       float64
}

// ResolvedCircuitBreaker holds parsed circuit breaker settings for an operation.
type ResolvedCircuitBreaker struct {
	FailureThreshold int
	Window           time.Duration
	Cooldown         time.Duration
}

// Event represents a resolved span event emitted during an operation.
type Event struct {
	Name       string
	Delay      time.Duration
	Attributes Attributes
}

// Link represents a resolved span link to another operation, with optional attributes.
type Link struct {
	Operation  *Operation
	Attributes Attributes
}

// Operation represents a resolved operation with pointers to downstream calls.
type Operation struct {
	Service    *Service
	Name       string
	Ref        string
	Duration   Distribution
	ErrorRate  float64
	Calls      []Call
	CallStyle  string
	Attributes Attributes
	// Baggage is the operation's declared baggage: service-level entries merged
	// with operation-level entries (operation wins). Set on the context when the
	// span starts and propagated to descendant spans.
	Baggage map[string]string
	// BaggageAsAttributes surfaces the baggage visible while the span is active
	// (inherited plus declared) as baggage.<key> span attributes.
	BaggageAsAttributes bool
	Events              []Event
	Links               []Link
	Metrics             []MetricDefinition
	Logs                []LogDefinition
	QueueDepth          int
	Backpressure        *ResolvedBackpressure
	CircuitBreaker      *ResolvedCircuitBreaker
}

// Call represents a resolved downstream call with optional modifiers.
type Call struct {
	Operation    *Operation
	Probability  float64
	Condition    string
	Count        int
	Timeout      time.Duration
	Retries      int
	RetryBackoff time.Duration
	Async        bool
	Producer     bool
}

// DomainResolver maps a domain identifier to attribute generators.
// Returns nil if the domain is not recognised.
type DomainResolver func(domain string) map[string]AttributeGenerator

// BuildTopology resolves a validated Config into a traversable Topology graph.
// cfg should have passed ValidateConfig first; BuildTopology still returns an
// error for malformed backpressure and circuit breaker values.
// An optional DomainResolver enables the domain field on operations.
func BuildTopology(cfg *Config, resolvers ...DomainResolver) (*Topology, error) {
	var resolve DomainResolver
	if len(resolvers) > 0 {
		resolve = resolvers[0]
	}

	topo := &Topology{
		Services: make(map[string]*Service, len(cfg.Services)),
	}

	// First pass: create all services and operations
	for _, svcCfg := range cfg.Services {
		svc := &Service{
			Name:               svcCfg.Name,
			Operations:         make(map[string]*Operation, len(svcCfg.Operations)),
			ResourceAttributes: svcCfg.ResourceAttributes,
			Attributes:         svcCfg.Attributes,
			Baggage:            svcCfg.Baggage,
		}
		if len(svcCfg.Metrics) > 0 {
			resolved, err := resolveMetrics(svcCfg.Metrics, svcCfg.Name, "")
			if err != nil {
				return nil, err
			}
			svc.Metrics = resolved
		}
		if len(svcCfg.Logs) > 0 {
			resolved, err := resolveLogs(svcCfg.Logs, fmt.Sprintf("service %q", svcCfg.Name))
			if err != nil {
				return nil, err
			}
			svc.Logs = resolved
		}
		for _, opCfg := range svcCfg.Operations {
			dist, err := ParseDistribution(opCfg.Duration)
			if err != nil {
				return nil, fmt.Errorf("service %q operation %q: %w", svcCfg.Name, opCfg.Name, err)
			}
			var errorRate float64
			if opCfg.ErrorRate != "" {
				errorRate, err = parseErrorRate(opCfg.ErrorRate)
				if err != nil {
					return nil, fmt.Errorf("service %q operation %q: %w", svcCfg.Name, opCfg.Name, err)
				}
			}
			var attrs map[string]AttributeGenerator
			if opCfg.Domain != "" {
				if resolve == nil {
					return nil, fmt.Errorf("service %q operation %q: domain %q specified but no domain resolver configured", svcCfg.Name, opCfg.Name, opCfg.Domain)
				}
				attrs = resolve(opCfg.Domain)
				if attrs == nil {
					return nil, fmt.Errorf("service %q operation %q: unknown domain %q", svcCfg.Name, opCfg.Name, opCfg.Domain)
				}
			}
			if len(opCfg.Attributes) > 0 {
				if attrs == nil {
					attrs = make(map[string]AttributeGenerator, len(opCfg.Attributes))
				}
				for name, acfg := range opCfg.Attributes {
					gen, err := NewAttributeGenerator(acfg)
					if err != nil {
						return nil, fmt.Errorf("service %q operation %q attribute %q: %w", svcCfg.Name, opCfg.Name, name, err)
					}
					attrs[name] = gen
				}
			}
			// Effective baggage-as-attributes: operation overrides service default.
			baggageAsAttrs := false
			if svcCfg.BaggageAsAttributes != nil {
				baggageAsAttrs = *svcCfg.BaggageAsAttributes
			}
			if opCfg.BaggageAsAttributes != nil {
				baggageAsAttrs = *opCfg.BaggageAsAttributes
			}
			op := &Operation{
				Service:             svc,
				Name:                opCfg.Name,
				Ref:                 svcCfg.Name + "." + opCfg.Name,
				Duration:            dist,
				ErrorRate:           errorRate,
				CallStyle:           opCfg.CallStyle,
				Attributes:          NewAttributes(attrs),
				Baggage:             mergeDeclaredBaggage(svcCfg.Baggage, opCfg.Baggage),
				BaggageAsAttributes: baggageAsAttrs,
				QueueDepth:          opCfg.QueueDepth,
			}
			if len(opCfg.Metrics) > 0 {
				resolved, mErr := resolveMetrics(opCfg.Metrics, svcCfg.Name, opCfg.Name)
				if mErr != nil {
					return nil, mErr
				}
				op.Metrics = resolved
			}
			if len(opCfg.Logs) > 0 {
				resolved, lErr := resolveLogs(opCfg.Logs, fmt.Sprintf("service %q operation %q", svcCfg.Name, opCfg.Name))
				if lErr != nil {
					return nil, lErr
				}
				op.Logs = resolved
			}
			if opCfg.Backpressure != nil {
				lt, ltErr := time.ParseDuration(opCfg.Backpressure.LatencyThreshold)
				if ltErr != nil {
					return nil, fmt.Errorf("service %q operation %q: backpressure: invalid latency_threshold: %w", svcCfg.Name, opCfg.Name, ltErr)
				}
				var errAdd float64
				if opCfg.Backpressure.ErrorRateAdd != "" {
					var eaErr error
					errAdd, eaErr = parseErrorRate(opCfg.Backpressure.ErrorRateAdd)
					if eaErr != nil {
						return nil, fmt.Errorf("service %q operation %q: backpressure: invalid error_rate_add: %w", svcCfg.Name, opCfg.Name, eaErr)
					}
				}
				op.Backpressure = &ResolvedBackpressure{
					LatencyThreshold:   lt,
					DurationMultiplier: opCfg.Backpressure.DurationMultiplier,
					ErrorRateAdd:       errAdd,
				}
			}
			if opCfg.CircuitBreaker != nil {
				w, wErr := time.ParseDuration(opCfg.CircuitBreaker.Window)
				if wErr != nil {
					return nil, fmt.Errorf("service %q operation %q: circuit_breaker: invalid window: %w", svcCfg.Name, opCfg.Name, wErr)
				}
				cd, cdErr := time.ParseDuration(opCfg.CircuitBreaker.Cooldown)
				if cdErr != nil {
					return nil, fmt.Errorf("service %q operation %q: circuit_breaker: invalid cooldown: %w", svcCfg.Name, opCfg.Name, cdErr)
				}
				op.CircuitBreaker = &ResolvedCircuitBreaker{
					FailureThreshold: opCfg.CircuitBreaker.FailureThreshold,
					Window:           w,
					Cooldown:         cd,
				}
			}
			if len(opCfg.Events) > 0 {
				op.Events = make([]Event, len(opCfg.Events))
				for i, evtCfg := range opCfg.Events {
					evt := Event{Name: evtCfg.Name}
					if evtCfg.Delay != "" {
						var err error
						evt.Delay, err = time.ParseDuration(evtCfg.Delay)
						if err != nil {
							return nil, fmt.Errorf("service %q operation %q event %q: invalid delay: %w", svcCfg.Name, opCfg.Name, evtCfg.Name, err)
						}
					}
					if len(evtCfg.Attributes) > 0 {
						gens := make(map[string]AttributeGenerator, len(evtCfg.Attributes))
						for name, acfg := range evtCfg.Attributes {
							gen, err := NewAttributeGenerator(acfg)
							if err != nil {
								return nil, fmt.Errorf("service %q operation %q event %q attribute %q: %w", svcCfg.Name, opCfg.Name, evtCfg.Name, name, err)
							}
							gens[name] = gen
						}
						evt.Attributes = NewAttributes(gens)
					}
					op.Events[i] = evt
				}
			}
			svc.Operations[opCfg.Name] = op
		}
		topo.Services[svcCfg.Name] = svc
	}

	// Second pass: resolve call and link references
	for _, svcCfg := range cfg.Services {
		for _, opCfg := range svcCfg.Operations {
			op := topo.Services[svcCfg.Name].Operations[opCfg.Name]
			for _, linkCfg := range opCfg.Links {
				_, linkOp, err := resolveRef(topo, linkCfg.Ref)
				if err != nil {
					return nil, fmt.Errorf("service %q operation %q: link: %w", svcCfg.Name, opCfg.Name, err)
				}
				var attrs Attributes
				if len(linkCfg.Attributes) > 0 {
					gens := make(map[string]AttributeGenerator, len(linkCfg.Attributes))
					for name, acfg := range linkCfg.Attributes {
						gen, genErr := NewAttributeGenerator(acfg)
						if genErr != nil {
							return nil, fmt.Errorf("service %q operation %q link %q attribute %q: %w", svcCfg.Name, opCfg.Name, linkCfg.Ref, name, genErr)
						}
						gens[name] = gen
					}
					attrs = NewAttributes(gens)
				}
				op.Links = append(op.Links, Link{
					Operation:  linkOp,
					Attributes: attrs,
				})
			}
			for _, callCfg := range opCfg.Calls {
				_, targetOp, err := resolveRef(topo, callCfg.Target)
				if err != nil {
					return nil, fmt.Errorf("service %q operation %q: %w", svcCfg.Name, opCfg.Name, err)
				}
				call := Call{
					Operation:   targetOp,
					Probability: callCfg.Probability,
					Condition:   callCfg.Condition,
					Count:       callCfg.Count,
					Retries:     callCfg.Retries,
					Async:       callCfg.Async,
					Producer:    callCfg.Producer,
				}
				if callCfg.Timeout != "" {
					call.Timeout, err = time.ParseDuration(callCfg.Timeout)
					if err != nil {
						return nil, fmt.Errorf("service %q operation %q: call %q: invalid timeout: %w", svcCfg.Name, opCfg.Name, callCfg.Target, err)
					}
				}
				if callCfg.RetryBackoff != "" {
					call.RetryBackoff, err = time.ParseDuration(callCfg.RetryBackoff)
					if err != nil {
						return nil, fmt.Errorf("service %q operation %q: call %q: invalid retry_backoff: %w", svcCfg.Name, opCfg.Name, callCfg.Target, err)
					}
				}
				op.Calls = append(op.Calls, call)
			}
		}
	}

	// Detect cycles
	if err := detectCycles(topo); err != nil {
		return nil, err
	}

	// Detect root operations (not called by any other operation)
	topo.Roots = findRoots(topo)

	return topo, nil
}

// resolveMetrics converts MetricConfig entries into MetricDefinitions.
func resolveMetrics(configs []MetricConfig, svcName, opName string) ([]MetricDefinition, error) {
	defs := make([]MetricDefinition, len(configs))
	for i, mc := range configs {
		def := MetricDefinition{
			Name:       mc.Name,
			Type:       mc.Type,
			Unit:       mc.Unit,
			Min:        mc.Min,
			Max:        mc.Max,
			ErrorsOnly: mc.ErrorsOnly,
		}
		if mc.Walk != "" {
			walk, err := time.ParseDuration(mc.Walk)
			if err != nil {
				ctx := fmt.Sprintf("service %q", svcName)
				if opName != "" {
					ctx = fmt.Sprintf("service %q operation %q", svcName, opName)
				}
				return nil, fmt.Errorf("%s: metric %q: invalid walk: %w", ctx, mc.Name, err)
			}
			def.Walk = walk
		}
		if mc.Interval != "" {
			interval, err := time.ParseDuration(mc.Interval)
			if err != nil {
				ctx := fmt.Sprintf("service %q", svcName)
				if opName != "" {
					ctx = fmt.Sprintf("service %q operation %q", svcName, opName)
				}
				return nil, fmt.Errorf("%s: metric %q: invalid interval: %w", ctx, mc.Name, err)
			}
			def.Interval = interval
		}
		if mc.Value != "" {
			dist, err := ParseFloatDistribution(mc.Value)
			if err != nil {
				ctx := fmt.Sprintf("service %q", svcName)
				if opName != "" {
					ctx = fmt.Sprintf("service %q operation %q", svcName, opName)
				}
				return nil, fmt.Errorf("%s: metric %q: %w", ctx, mc.Name, err)
			}
			def.Value = &dist
		}
		if mc.Type == metricTypeGauge && def.Value == nil {
			ctx := fmt.Sprintf("service %q", svcName)
			if opName != "" {
				ctx = fmt.Sprintf("service %q operation %q", svcName, opName)
			}
			return nil, fmt.Errorf("%s: metric %q: gauge requires a value", ctx, mc.Name)
		}
		if len(mc.Attributes) > 0 {
			gens := make(map[string]AttributeGenerator, len(mc.Attributes))
			for name, acfg := range mc.Attributes {
				gen, err := NewAttributeGenerator(acfg)
				if err != nil {
					ctx := fmt.Sprintf("service %q", svcName)
					if opName != "" {
						ctx = fmt.Sprintf("service %q operation %q", svcName, opName)
					}
					return nil, fmt.Errorf("%s: metric %q attribute %q: %w", ctx, mc.Name, name, err)
				}
				gens[name] = gen
			}
			def.Attributes = NewAttributes(gens)
		}
		defs[i] = def
	}
	return defs, nil
}

// resolveLogs converts LogConfig entries into LogDefinitions.
// Severity is normalised to uppercase; delay strings are parsed to durations.
// errCtx prefixes error messages (e.g. `service "gateway"` or `scenario "incident" override "svc.op"`).
func resolveLogs(configs []LogConfig, errCtx string) ([]LogDefinition, error) {
	defs := make([]LogDefinition, len(configs))
	for i, lc := range configs {
		def := LogDefinition{
			Severity:    strings.ToUpper(lc.Severity),
			Body:        lc.Body,
			Condition:   lc.Condition,
			AtEnd:       lc.At == logAtEnd,
			Probability: 1.0,
		}
		if !validLogSeverity[def.Severity] {
			return nil, fmt.Errorf("%s: log[%d]: invalid severity %q", errCtx, i, lc.Severity)
		}
		if lc.Probability != nil {
			def.Probability = *lc.Probability
		}
		if lc.Delay != "" {
			d, err := time.ParseDuration(lc.Delay)
			if err != nil {
				return nil, fmt.Errorf("%s: log[%d]: invalid delay: %w", errCtx, i, err)
			}
			def.Delay = d
		}
		if len(lc.Attributes) > 0 {
			gens := make(map[string]AttributeGenerator, len(lc.Attributes))
			for name, acfg := range lc.Attributes {
				gen, err := NewAttributeGenerator(acfg)
				if err != nil {
					return nil, fmt.Errorf("%s: log[%d] attribute %q: %w", errCtx, i, name, err)
				}
				gens[name] = gen
			}
			def.Attributes = NewAttributes(gens)
		}
		defs[i] = def
	}
	return defs, nil
}

// resolveRef resolves a "service.operation" reference string to pointers.
func resolveRef(topo *Topology, ref string) (*Service, *Operation, error) {
	// Split on first dot only to allow dots in operation names
	svcName, opName, ok := strings.Cut(ref, ".")
	if !ok {
		return nil, nil, fmt.Errorf("reference %q must be in service.operation format", ref)
	}

	svc, ok := topo.Services[svcName]
	if !ok {
		return nil, nil, fmt.Errorf("reference %q: service %q not found", ref, svcName)
	}
	op, ok := svc.Operations[opName]
	if !ok {
		return nil, nil, fmt.Errorf("reference %q: operation %q not found in service %q", ref, opName, svcName)
	}
	return svc, op, nil
}

// findRoots returns operations that are not called by any other operation.
func findRoots(topo *Topology) []*Operation {
	called := make(map[*Operation]bool)
	for _, svc := range topo.Services {
		for _, op := range svc.Operations {
			for _, call := range op.Calls {
				called[call.Operation] = true
			}
		}
	}

	var roots []*Operation
	for _, svc := range topo.Services {
		for _, op := range svc.Operations {
			if !called[op] {
				roots = append(roots, op)
			}
		}
	}
	slices.SortFunc(roots, func(a, b *Operation) int {
		if c := cmp.Compare(a.Service.Name, b.Service.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return roots
}

// detectCycles performs DFS cycle detection across all operations.
func detectCycles(topo *Topology) error {
	const (
		unvisited = iota
		visiting
		visited
	)
	state := make(map[*Operation]int)

	var visit func(op *Operation) error
	visit = func(op *Operation) error {
		switch state[op] {
		case visiting:
			return fmt.Errorf("cycle detected involving %s", op.Ref)
		case visited:
			return nil
		}
		state[op] = visiting
		for _, call := range op.Calls {
			if err := visit(call.Operation); err != nil {
				return err
			}
		}
		state[op] = visited
		return nil
	}

	for _, svc := range topo.Services {
		for _, op := range svc.Operations {
			if state[op] == unvisited {
				if err := visit(op); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
