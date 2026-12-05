package drawdown_test

import (
	"strings"
	"testing"
)

// TestCompile_SaysDidYouMean: the compile check's error for a misspelt
// command names the closest ones the server has (draft's "did you mean",
// roadmap 12.4), still a 200 with no position, as any unknown command.
func TestCompile_SaysDidYouMean(t *testing.T) {
	w := newWorld(t)
	code, m, _ := w.call("POST", "/api/compile", map[string]string{"program": `(pipe (sorce "weather") (assess "late"))`})
	if code != 200 || m["line"] != nil || !strings.Contains(m["error"].(string), `unknown builtin "sorce": did you mean source? (known: assess, echo, source)`) {
		t.Errorf("misspelt command: %d %v", code, m)
	}
}
