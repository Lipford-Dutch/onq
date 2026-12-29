package api

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

// Every route whose description takes a limit refuses one that is not a
// positive number, instead of answering with the default page.
func TestLimitRefusesWhatIsNotANumber(t *testing.T) {
	b, err := os.ReadFile("openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name string `json:"name"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	env := newTestEnv(t)
	routes := 0
	for path, methods := range spec.Paths {
		for _, p := range methods["get"].Parameters {
			if p.Name != "limit" {
				continue
			}
			routes++
			url := "/api/v1" + strings.TrimPrefix(path, "/api/v1")
			for _, bad := range []string{"x", "0", "-1", "1.5", "10x"} {
				rr := env.do("GET", url+"?limit="+bad, env.readToken, "", nil)
				if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "INVALID_ARGUMENT") {
					t.Errorf("%s?limit=%s: %d %s", url, bad, rr.Code, rr.Body)
				}
			}
			for _, ok := range []string{"", "1", "100000"} { // above the most is the most
				if rr := env.do("GET", url+"?limit="+ok, env.readToken, "", nil); rr.Code != http.StatusOK {
					t.Errorf("%s?limit=%s: %d %s", url, ok, rr.Code, rr.Body)
				}
			}
		}
	}
	if routes < 2 {
		t.Errorf("found %d routes with a limit, want runs and events", routes)
	}
}
