package cclog

import (
	"os"
	"strconv"
	"testing"
)

// BenchmarkParseReal parses a sample of the real transcripts on one core. It runs only when ATE_SAMPLE is set to
// a stride (use every Nth file), so the normal test run never reads ~/.claude:
//
//	ATE_SAMPLE=15 go test ./internal/cclog -run xxx -bench ParseReal -cpuprofile cpu.out
func BenchmarkParseReal(b *testing.B) {
	stride, _ := strconv.Atoi(os.Getenv("ATE_SAMPLE"))
	if stride < 1 {
		b.Skip("set ATE_SAMPLE=N to benchmark on real transcripts")
	}
	var files [][]byte
	var total int64
	for i, p := range FindTranscripts(0) {
		if i%stride != 0 {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		files = append(files, data)
		total += int64(len(data))
	}
	b.SetBytes(total)
	b.ReportMetric(float64(len(files)), "files")
	opts := DefaultOptions()
	opts.NoPrefilter = os.Getenv("ATE_NOFILTER") != ""
	ps := NewParser(opts)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, data := range files {
			ps.Parse(data)
		}
	}
}
