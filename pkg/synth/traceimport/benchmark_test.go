// Benchmarks for the end-to-end import pipeline, including import assessment.
package traceimport

import (
	"bytes"
	"os"
	"testing"
)

func BenchmarkImportStdouttrace(b *testing.B) {
	data, err := os.ReadFile("testdata/basic-topology-stdout.jsonl")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Import(bytes.NewReader(data), Options{Format: FormatStdouttrace}); err != nil {
			b.Fatal(err)
		}
	}
}
