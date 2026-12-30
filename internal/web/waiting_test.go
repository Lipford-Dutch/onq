package web

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Lipford-Dutch/onq/internal/store/storetest"
)

// A re-run that has not started yet is not resumed from the web, not even
// from its first step by name; its page's Re-run button runs every step.
func TestRerunNotStartedWeb(t *testing.T) {
	skipWithoutShell(t)
	s := newSite(t, fixtureSecrets, map[string]string{"send.yaml": storetest.Send})
	path := fmt.Sprintf("/runs/%d", storetest.WaitingSend(t, s.folder.DB, "send"))
	tok := s.token(t, path)
	before := storetest.Count(t, s.folder.DB)
	for _, form := range []url.Values{{"csrf": {tok}}, {"csrf": {tok}, "from_step": {"send"}}} {
		code, _, page := s.post(t, path+"/rerun", form, nil)
		if code != http.StatusUnprocessableEntity || !strings.Contains(html.UnescapeString(page), storetest.NotStarted+"Re-run re-runs every step") {
			t.Errorf("POST %v: %d\n%s", form, code, page)
		}
	}
	if n := storetest.Count(t, s.folder.DB); n != before {
		t.Errorf("%s after the refusals, %s before", n, before)
	}
	if code, loc, _ := s.post(t, path+"/rerun", url.Values{"csrf": {tok}, "all": {"true"}}, nil); code != http.StatusSeeOther || !strings.HasPrefix(loc, "/runs/") {
		t.Errorf("re-run of every step: %d %q", code, loc)
	}
}
