# Changelog

All notable changes to motel are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Filtering and routing invariants for collector pipeline testing.
  `pkg/pipelinetest` gains `CheckFilterCorrectness` (a filter's output is
  exactly the caller's keep/drop partition of the sent spans),
  `CheckRoutingConsistency` (no trace split across backends),
  `CheckRouteCompleteness` (no span falls through the routing rules), and
  `ParseSpanKey`. Multi-backend pipelines are driven by the new `StartMulti`,
  which exposes each sink to the config template as `{{index .SinkURLs N}}`
  (`Start` and `{{.SinkURL}}` are unchanged). Property tests in
  `pkg/synth/pipeline_filter_test.go` and `pkg/synth/pipeline_routing_test.go`
  assert the invariants against a real collector — skipping per-component on
  builds without `filter`/`routing` — and demonstrate the misconfigurations
  they catch: per-span routing splitting traces, and a defaultless routing
  table silently discarding unmatched spans. See
  `docs/how-to/test-filtering-routing.md`. (#75)
- `GenerateTraces` now forwards a `[]SpanObserver` (new `GenerateOptions.Observers`
  field) so embedders can receive motel's authoritative per-span `SpanInfo`
  (`ParentService`/`ParentOperation`, `IsError`, `Kind`, `Scenarios`, `Attrs`)
  alongside OTLP emission, matching the observer hooks already exposed by `Run`
  and replay. A nil or empty slice preserves the exporter-only behavior. (#240)
- OTel baggage in topology definitions. A `baggage:` map can be declared at the
  service and/or operation level (operation entries overlay service entries).
  When a span starts, its declared baggage is set on the trace context and
  propagates to every descendant span, including across the simulated service
  boundary. Set `baggage_as_attributes: true` at the service or operation level
  (operation overrides service) to surface the baggage visible on a span —
  inherited and declared — as `baggage.<key>` attributes, mirroring collector
  baggage-copy processors so it is observable to a downstream OTLP consumer.
  Baggage keys are validated as W3C baggage tokens. Works in both batch and
  realtime emission. See `docs/examples/baggage.yaml`. (#212)
- Nix flake. `nix run github:andrewh/motel` runs motel without installing it,
  `nix build` builds it, and `nix develop` provides a development shell with
  the Go toolchain. (#274)

## [0.11.0] - 2026-07-08

### Changed

- Sync calls that target an operation on the caller's own service now emit
  `INTERNAL` spans instead of `CLIENT`, matching the OTel SpanKind spec: an
  in-process sub-operation crosses no remote boundary. Cross-service sync
  calls still emit `CLIENT`, and `async`/`producer` callees keep
  `CONSUMER`/`PRODUCER` regardless of service. Replay mode derives kinds by
  the same rule: a recorded child span on its parent's service replays as
  `INTERNAL`. (#213, #231)

### Added

- Public trace-generation API in `pkg/synth`: `GenerateTraces` emits N traces
  from a `*Topology` with a given seed and span limit through any
  caller-provided `TracerProvider` (adapted with `TracerProviderSource`), so
  collector pipeline tests and other embedders can drive generation without
  reaching into the unexported engine internals. The pipeline-testing
  proof-of-concept now generates through it. (#199, #234)

- Sampling trace-integrity invariants for collector pipeline testing, exported
  from `pkg/pipelinetest` as `CheckParentsKept`, `CheckWholeTraces`, and
  `CheckNoFabrication`. They assert that a sampling processor never orphans a
  child span, never keeps a trace partially, and never fabricates spans, with
  [rapid](https://github.com/flyingmutant/rapid) shrinking any violation to the
  minimal trace shape that triggers it. The harness was subsequently hardened
  and generalised. See `docs/how-to/test-sampling-integrity.md`. (#74, #235, #236)

### Dependencies

- OTLP metric and trace HTTP exporters bumped (#228, #229)

## [0.9.2] - 2026-07-02

_Tagged after [0.10.0] from a later commit; the version number is out of
sequence with its release date. The next minor release is [0.11.0], not a
0.10.x line._

### Added

- `producer: true` call modifier emits a `PRODUCER` span for an asynchronous
  enqueue/publish step, the fifth OTel span kind. It pairs with the existing
  `async` (`CONSUMER`) calls and span links to model cross-trace messaging:
  a producer publish span on one service and a linked consumer span on another.
  See `docs/examples/producer-consumer.yaml`. (#214, #230)

- Attributes on span links (#227)

- Reader-based replay entry points `ScanRecordingFrom(io.Reader)` and
  `ReplayRecordingFrom(ctx, io.Reader, …)` so non-filesystem callers (such as
  `pkg/synth` compiled to `js/wasm`) can replay in-memory recordings. The
  existing path-based `ScanRecording`/`ReplayRecording` now delegate to them;
  no behavior change for CLI callers. (#216)

### Fixed

- Decode hex-encoded OTLP trace and span IDs on import
- Fold self-nested spans instead of dropping self-referential call edges;
  propagate folded errors and preserve repeated-call counts

### Dependencies

- OTLP log/metric exporters, stdout log/metric exporters, and
  `pgregory.net/rapid` bumped

## [0.10.0] - 2026-06-17

### Added

- Replay mode: `motel import --record <file>` writes a newline-delimited
  recording sidecar of the source traces alongside the inferred topology, and a
  `mode: replay` config (with `recording: <file>`) re-emits the recorded trace
  shape, timestamps, attributes, and errors via `motel run`. Trace and span IDs
  are regenerated by default, or preserved with `--preserve-ids`. Timestamps are
  shifted to run time by default, or preserved verbatim with `--verbatim`.
  Non-realtime only for now; span kind is derived from tree position. (#209)
- OTLP collector pipeline test harness
- In-memory config parser exposed from `pkg/synth`
- Import result counts exposed on the import API
- OTLP operational ergonomics
- Canary export failures surfaced in `motel doctor`

### Fixed

- Support Grafana OTLP JSON exports on import; preserve OTLP JSON edge cases

### Performance

- Decode OTLP/JSON without the protobuf runtime

## [0.9.1] - 2026-06-14

### Added

- Meta trace summary import workflow: `motel import --format meta-summary`
- Import confidence diagnostics reported against `--min-traces`

## [0.9.0] - 2026-06-13

Same code as [0.8.1]. Tagged as the minor release for the `motel check`
checks-file workflow and trace-import additions.

## [0.8.1] - 2026-06-13

### Added

- Checks-file support for `motel check` (#178)
- Swarm-inspired sampling strategy for `motel check`
- Jaeger JSON trace import for Grafana Explore Tempo downloads (#170)
- `dgggen` tool for generating production-shaped call graphs (#166)
- Showboat demos for checks files and swarm-inspired sampling

### Fixed

- Telemetry lifecycle and exporter shutdown stability (#176)
- Metric offset exporter test stability (#177)

### Changed

- Engine observability and seeded-run determinism (#168)

### Dependencies

- OTel trace, log, stdout trace, metric SDK, and OTLP proto dependencies bumped
  (#160, #161, #162, #163, #164)

## [0.8.0] - 2026-06-12

### Added

- Topology-driven log generation (#145)
- Scenario overrides for topology-driven logs (#156)
- Semantic convention signal-type queries and log attribute validation (#158)

### Changed

- Replaced CLAUDE.md with AGENTS.md (#159)
- Documented log attribute warnings in the validate reference

## [0.7.4] - 2026-06-11

### Dependencies

- OTel metric exporter bumped (#126)
- OTel SDK and API packages bumped to 1.41.0 (#127, #128, #129, #130)

## [0.7.3] - 2026-06-10

### Added

- Topology-driven metrics generation (#135)
- Scenario-aware exploration in `motel check` (#143)
- Empirical trace metric validation for `motel check` (#144)
- GitHub Pages documentation site (#142)
- Documentation site navigation for demos and research (#150, #151)

### Changed

- Metric timestamp offset support (#141)
- Resource `service.name` preferred when importing stdouttrace data (#147)
- Demo and MkDocs path fixes (#152, #153, #154)
- GitHub Pages actions updated for Node 24 runtime (#149)

## [0.7.2] - 2026-03-06

### Added

- InstrumentationScope fields populated in trace output (#131)

## [0.7.1] - 2026-03-05

### Added

- `motel emit` command for inline trace generation (#125)

## [0.7.0] - 2026-03-04

### Added

- DGG call-graph to motel topology converter and demo (#100)
- Property-test topology generator using production graph distributions (#109)
- Async call support for fire-and-forget trace propagation (#95)
- CONSUMER span kind for async call targets (#116)
- Configurable per-service resource attributes (#117)
- Span events on operations (#118)
- Span link support (#123)
- Span events demo and DSL reference updates (#121)

### Changed

- Service-level attributes migrated to `resource_attributes` (#122)
- Async and retries documentation clarified as caller-side behavior

### Dependencies

- GoReleaser and upload-artifact actions bumped (#103, #104)
- OTel exporters bumped (#105, #106, #107, #108)

## [0.6.4] - 2026-02-25

### Added

- Time offset (`--offset`) for events from `motel run` (#98)
- DeathStarBench example topologies (#97)

### Fixed

- Integer attribute values for numeric weighted choices (#96)

## [0.6.3] - 2026-02-24

### Fixed

- Per-service `service.name` resource applied correctly to metrics and logs (#91)
- Concurrent shutdown of exporters extracted into helper (#91)

## [0.6.2] - 2026-02-24

### Added

- Accept HTTP/HTTPS URLs as topology source with size limits and redirect caps (#89)
- How-to guide for visualising traces

## [0.6.1] - 2026-02-24

### Added

- Percentile distribution reporting (p50/p95/p99/max) to `motel check` (#84)
- Godoc comments on exported symbols (#83)

## [0.6.0] - 2026-02-23

### Added

- `motel check` command for structural topology analysis (#67)
- Internal gateway example topology
- Fuzz targets for property tests

## [0.5.4] - 2026-02-23

### Fixed

- Manpage missing from release archives (#65)
- Inaccurate claims about Weaver and semantic convention format ownership
- Overlapping scenario labels in SVG preview

## [0.5.3] - 2026-02-23

### Changed

- Manpage included in Homebrew install (#65)

## [0.5.2] - 2026-02-23

### Added

- `--pprof` flag on `motel run` for profiling (#64)
- `motel preview` command for traffic visualisation
- Engine benchmarks and performance profile documentation
- How-to guides for collector testing, observability testing, and otel-cli (#60)
- How-to guide for testing backend integrations (#59)

### Removed

- Poisson traffic pattern

## [0.5.1] - 2026-02-21

### Added

- `--label-scenarios` flag for scenario provenance on spans (#46)
- Property tests using `pgregory.net/rapid` (#38)

### Fixed

- LICENSE updated to exact Apache 2.0 text (#47)

## [0.5.0] - 2026-02-21

### Added

- `--semconv` flag for user-provided semantic conventions (#37)

### Fixed

- Lint warnings: unchecked `fmt.Fprintf` return, gofmt alignment (#34)

## [0.4.0] - 2026-02-21

### Changed

- Improved CLI error messages and usability (#33)

## [0.3.1] - 2026-02-21

### Changed

- Better validation errors and missing collector detection (#31)

## [0.2.1] - 2026-02-21

### Added

- `gofmt -s` check to lint target (#20)

### Changed

- Pre-compute `Operation.Ref` to avoid hot-path string concatenation (#23)
- Restored and reorganised documentation (#22)

### Dependencies

- OTel exporters bumped to latest (#21)
- `actions/setup-go` 5 → 6 (#14)
- `actions/checkout` 4 → 6, `actions/upload-artifact` 4 → 6 (#12, #13)
- `github.com/spf13/cobra` 1.9.1 → 1.10.2 (#16)

## [0.2.0] - 2026-02-20

Initial public release. Extracted from motel-kitchen (#1).

### Added

- `motel run` command for generating synthetic OpenTelemetry traces
- `motel.version` resource attribute (#10)
- YAML topology format for defining services, operations, calls, and traffic
- OTLP and stdout exporters
- Homebrew tap via GoReleaser
- Community files (CONTRIBUTING, CODE_OF_CONDUCT, SECURITY)

[Unreleased]: https://github.com/andrewh/motel/compare/v0.11.0...HEAD
[0.11.0]: https://github.com/andrewh/motel/compare/v0.9.2...v0.11.0
[0.9.2]: https://github.com/andrewh/motel/compare/v0.10.0...v0.9.2
[0.10.0]: https://github.com/andrewh/motel/compare/v0.9.1...v0.10.0
[0.9.1]: https://github.com/andrewh/motel/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/andrewh/motel/compare/v0.8.1...v0.9.0
[0.8.1]: https://github.com/andrewh/motel/compare/v0.8.0...v0.8.1
[0.8.0]: https://github.com/andrewh/motel/compare/v0.7.4...v0.8.0
[0.7.4]: https://github.com/andrewh/motel/compare/v0.7.3...v0.7.4
[0.7.3]: https://github.com/andrewh/motel/compare/v0.7.2...v0.7.3
[0.7.2]: https://github.com/andrewh/motel/compare/v0.7.1...v0.7.2
[0.7.1]: https://github.com/andrewh/motel/compare/v0.7.0...v0.7.1
[0.7.0]: https://github.com/andrewh/motel/compare/v0.6.4...v0.7.0
[0.6.4]: https://github.com/andrewh/motel/compare/v0.6.3...v0.6.4
[0.6.3]: https://github.com/andrewh/motel/compare/v0.6.2...v0.6.3
[0.6.2]: https://github.com/andrewh/motel/compare/v0.6.1...v0.6.2
[0.6.1]: https://github.com/andrewh/motel/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/andrewh/motel/compare/v0.5.4...v0.6.0
[0.5.4]: https://github.com/andrewh/motel/compare/v0.5.3...v0.5.4
[0.5.3]: https://github.com/andrewh/motel/compare/v0.5.2...v0.5.3
[0.5.2]: https://github.com/andrewh/motel/compare/v0.5.1...v0.5.2
[0.5.1]: https://github.com/andrewh/motel/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/andrewh/motel/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/andrewh/motel/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/andrewh/motel/compare/v0.2.1...v0.3.1
[0.2.1]: https://github.com/andrewh/motel/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/andrewh/motel/releases/tag/v0.2.0
