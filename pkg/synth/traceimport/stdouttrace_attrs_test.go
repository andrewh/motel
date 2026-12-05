package traceimport

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseStdouttrace_V148Fixture(t *testing.T) {
	f, err := os.Open("testdata/stdouttrace-v1.48.jsonl")
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	spans, err := ParseSpans(f, FormatAuto)
	require.NoError(t, err)
	require.Len(t, spans, 2)

	child, root := spans[0], spans[1]
	assert.Equal(t, "db.query", child.Operation)
	assert.Equal(t, "checkout", child.Service)
	assert.Equal(t, root.SpanID, child.ParentID)
	assert.True(t, child.IsError)
	assert.Empty(t, child.Attributes)

	assert.Equal(t, "GET /cart", root.Operation)
	assert.Equal(t, "checkout", root.Service)
	assert.Empty(t, root.ParentID)
	assert.False(t, root.IsError)
	assert.Equal(t, []string{"deployment.environment", "service.name"}, root.ResourceKeys)
	assert.Equal(t, map[string]string{
		"http.method":      "GET",
		"http.status_code": "200",
		"cached":           "true",
		"ratio":            "0.5",
		"tags":             "[a b]",
		"ids":              "[1 2]",
	}, root.Attributes)
	assert.Equal(t, map[string]any{
		"http.method":      "GET",
		"http.status_code": int64(200),
		"cached":           true,
		"ratio":            0.5,
		"tags":             nil,
		"ids":              nil,
	}, root.TypedAttributes)
}

func TestParseStdouttrace_V148UntypedAttributes(t *testing.T) {
	line := `{"Name":"op","SpanContext":{"TraceID":"t1","SpanID":"s1"},"Parent":{"TraceID":"t1","SpanID":"0000000000000000"},"StartTime":"2024-01-01T00:00:00Z","EndTime":"2024-01-01T00:00:01Z","Attributes":[{"synth.service":"fallback"},{"large":9007199254740993},{"float":1e21},{"nan":"NaN"},{"empty":null},{"map":{"a":1}}],"Resource":{"service.name":"unknown_service:app"},"Status":{"Code":"Unset"},"InstrumentationScope":{"Name":"scope","Attributes":{}}}`

	spans, err := ParseSpans(strings.NewReader(line), FormatStdouttrace)
	require.NoError(t, err)
	require.Len(t, spans, 1)

	s := spans[0]
	assert.Equal(t, "fallback", s.Service)
	assert.Equal(t, int64(9007199254740993), s.TypedAttributes["large"])
	assert.InDelta(t, 1e21, s.TypedAttributes["float"], 0)
	assert.Equal(t, "NaN", s.TypedAttributes["nan"])
	assert.Nil(t, s.TypedAttributes["empty"])
	assert.Nil(t, s.TypedAttributes["map"])
	assert.Equal(t, []string{"service.name"}, s.ResourceKeys)
}

func TestSDKAttrs_RejectsMalformedAttributes(t *testing.T) {
	tests := map[string]string{
		"scalar":         `"x"`,
		"typed key":      `[{"Key":1,"Value":{"Type":"STRING","Value":"x"}}]`,
		"typed value":    `[{"Key":"k","Value":"x"}]`,
		"list element":   `[1]`,
		"object entries": `{"k":}`,
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			var attrs sdkAttrs
			require.Error(t, attrs.UnmarshalJSON([]byte(input)))
		})
	}
}
