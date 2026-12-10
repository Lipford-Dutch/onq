package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/tokens"
)

type tokenRow struct {
	ID        string
	Name      string
	Scopes    string
	Workflows string
	Created   string
	Expires   string
	Expired   bool
}

type tokensPage struct {
	base
	Available bool
	Tokens    []tokenRow
	Problem   string
	Notice    string
	// Form repopulation on error
	Name      string
	Workflows string
	Expires   string
	// One-time reveal after creation
	CreatedName      string
	CreatedPlaintext string
	BaseURL          string
	SnippetClaude    string
	SnippetCodex     string
	SnippetCLI       string
	SnippetCurl      string
}

func (s *server) requestBaseURL(r *http.Request) string {
	scheme := "http"
	if s.secure(r) {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "127.0.0.1:8377"
	}
	return scheme + "://" + host
}

func (s *server) buildTokensPage(w http.ResponseWriter, r *http.Request) tokensPage {
	p := tokensPage{
		base:      s.base(w, r, "tokens"),
		Available: s.Tokens != nil,
		BaseURL:   s.requestBaseURL(r),
	}
	if s.Tokens == nil {
		return p
	}
	now := s.Now()
	for _, t := range s.Tokens.Current().List() {
		sc := make([]string, len(t.Scopes))
		for i, x := range t.Scopes {
			sc[i] = string(x)
		}
		wfs := "all"
		if len(t.Workflows) > 0 {
			wfs = strings.Join(t.Workflows, ", ")
		}
		exp := "never"
		if t.ExpiresAt != nil {
			exp = t.ExpiresAt.UTC().Format("2006-01-02")
		}
		p.Tokens = append(p.Tokens, tokenRow{
			ID:        t.ID,
			Name:      s.clean(t.Name),
			Scopes:    strings.Join(sc, ", "),
			Workflows: s.clean(wfs),
			Created:   t.CreatedAt.UTC().Format("2006-01-02"),
			Expires:   exp,
			Expired:   t.Expired(now),
		})
	}
	return p
}

func (s *server) tokensPage(w http.ResponseWriter, r *http.Request) {
	p := s.buildTokensPage(w, r)
	if r.URL.Query().Get("revoked") == "1" {
		p.Notice = "Token revoked."
	}
	s.page(w, http.StatusOK, "tokens", p)
}

func (s *server) createToken(w http.ResponseWriter, r *http.Request) {
	if s.Tokens == nil {
		s.fail(w, r, http.StatusNotFound, "Not available", "Token management is not enabled on this server.", nil)
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	rawWorkflows := strings.TrimSpace(r.PostFormValue("workflows"))
	rawExpires := strings.TrimSpace(r.PostFormValue("expires"))

	var scopes []tokens.Scope
	for _, sc := range r.PostForm["scopes"] {
		scopes = append(scopes, tokens.Scope(strings.TrimSpace(sc)))
	}
	var wfList []string
	if rawWorkflows != "" {
		for _, part := range strings.Split(rawWorkflows, ",") {
			if p := strings.TrimSpace(part); p != "" {
				wfList = append(wfList, p)
			}
		}
	}
	var exp *time.Time
	if rawExpires != "" && rawExpires != "never" {
		d, err := parseExpiryInput(rawExpires, s.Now())
		if err != nil {
			p := s.buildTokensPage(w, r)
			p.Problem = err.Error()
			p.Name, p.Workflows, p.Expires = name, rawWorkflows, rawExpires
			s.page(w, http.StatusUnprocessableEntity, "tokens", p)
			return
		}
		exp = &d
	}

	who := s.who(r)
	createdBy := who.account
	var created tokens.Token
	var plaintext string
	_, err := s.Tokens.Update(func(set *tokens.Set) error {
		var err error
		created, plaintext, err = set.Add(tokens.CreateOptions{
			Name:      name,
			Scopes:    scopes,
			Workflows: wfList,
			ExpiresAt: exp,
			CreatedBy: createdBy,
			Now:       s.Now(),
		})
		return err
	})
	if err != nil {
		p := s.buildTokensPage(w, r)
		p.Problem = err.Error()
		p.Name, p.Workflows, p.Expires = name, rawWorkflows, rawExpires
		status := http.StatusUnprocessableEntity
		if errors.Is(err, tokens.ErrExists) {
			status = http.StatusConflict
		}
		s.page(w, status, "tokens", p)
		return
	}

	p := s.buildTokensPage(w, r)
	p.CreatedName = created.Name
	p.CreatedPlaintext = plaintext
	base := p.BaseURL
	p.SnippetClaude = fmt.Sprintf(`claude mcp add --transport http onq %s/mcp --header "Authorization: Bearer %s"`, base, plaintext)
	p.SnippetCodex = fmt.Sprintf("{\n  \"mcpServers\": {\n    \"onq\": {\n      \"type\": \"http\",\n      \"url\": %q,\n      \"headers\": {\n        \"Authorization\": \"Bearer %s\"\n      }\n    }\n  }\n}", base+"/mcp", plaintext)
	p.SnippetCLI = fmt.Sprintf("export ONQ_URL=%q\nexport ONQ_TOKEN=%q\nonq list", base, plaintext)
	p.SnippetCurl = fmt.Sprintf(`curl -H "Authorization: Bearer %s" %s/api/v1/workflows`, plaintext, base)
	s.page(w, http.StatusCreated, "tokens", p)
}

func (s *server) revokeToken(w http.ResponseWriter, r *http.Request) {
	if s.Tokens == nil {
		s.fail(w, r, http.StatusNotFound, "Not available", "Token management is not enabled on this server.", nil)
		return
	}
	id := r.PathValue("id")
	_, err := s.Tokens.Update(func(set *tokens.Set) error {
		_, err := set.Revoke(id)
		return err
	})
	if errors.Is(err, tokens.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "Not found", fmt.Sprintf("No token %q.", id), nil)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, "/tokens?revoked=1", http.StatusSeeOther)
}

func parseExpiryInput(raw string, now time.Time) (time.Time, error) {
	if strings.HasSuffix(raw, "d") {
		daysStr := strings.TrimSuffix(raw, "d")
		var days int
		if _, err := fmt.Sscanf(daysStr, "%d", &days); err == nil && days > 0 {
			return now.UTC().Add(time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return now.UTC().Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid expiry %q; use e.g. 30d, 24h, or RFC3339", raw)
}
