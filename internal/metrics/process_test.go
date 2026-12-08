package metrics

import (
	"strings"
	"testing"
)

func TestExportProcess(t *testing.T) {
	r := NewRegistry()
	ExportProcess(r)
	ExportProcess(r) // a restarted component may declare them again
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# TYPE go_goroutines gauge", "# TYPE go_gc_cycles_total counter", "# TYPE process_start_time_seconds gauge"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in\n%s", want, b.String())
		}
	}
	for _, line := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(line, "go_goroutines ") || strings.HasPrefix(line, "go_memstats_") {
			if strings.HasSuffix(line, " 0") {
				t.Errorf("no value: %s", line)
			}
		}
	}
}
