package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Lipford-Dutch/onq/internal/exit"
	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/tokens"
)

func init() { Register("tokens", runTokens) }

const tokensUsage = "tokens create <name> [--scopes read,run,...] [--workflows a,b] [--expires 30d] | tokens list | tokens revoke <name-or-id>"

func runTokens(c *Context) int {
	var scopesRaw, workflowsRaw, expiresRaw string
	args, err := c.Parse("tokens", func(fs *flag.FlagSet) {
		fs.StringVar(&scopesRaw, "scopes", "read", "comma-separated scopes: read,run,edit,admin")
		fs.StringVar(&workflowsRaw, "workflows", "", "optional comma-separated workflow slug allow-list")
		fs.StringVar(&expiresRaw, "expires", "", "optional expiry duration or RFC3339 (e.g. 30d, 24h)")
	})
	if err != nil || len(args) == 0 {
		return usage(c, tokensUsage)
	}
	rc, isRemote, code := c.remoteClient()
	if code != exit.OK {
		return code
	}
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return usage(c, "tokens list [--json]")
		}
		if isRemote {
			return c.remoteTokensList(rc)
		}
		return c.localTokensList()
	case "create":
		if len(args) != 2 {
			return usage(c, "tokens create <name> [--scopes read,run,...] [--workflows a,b] [--expires 30d]")
		}
		scopes, err := tokens.ParseScopes(scopesRaw)
		if err != nil {
			c.writeCLIError(0, "USAGE", err.Error())
			return exit.Usage
		}
		var wfs []string
		if strings.TrimSpace(workflowsRaw) != "" {
			for _, w := range strings.Split(workflowsRaw, ",") {
				if s := strings.TrimSpace(w); s != "" {
					wfs = append(wfs, s)
				}
			}
		}
		var exp *time.Time
		if strings.TrimSpace(expiresRaw) != "" {
			t, err := parseTokenExpiry(strings.TrimSpace(expiresRaw), time.Now().UTC())
			if err != nil {
				c.writeCLIError(0, "USAGE", err.Error())
				return exit.Usage
			}
			exp = &t
		}
		if isRemote {
			return c.remoteTokensCreate(rc, args[1], scopes, wfs, exp)
		}
		return c.localTokensCreate(args[1], scopes, wfs, exp)
	case "revoke":
		if len(args) != 2 {
			return usage(c, "tokens revoke <name-or-id>")
		}
		if isRemote {
			return c.remoteTokensRevoke(rc, args[1])
		}
		return c.localTokensRevoke(args[1])
	default:
		return usage(c, tokensUsage)
	}
}

func parseTokenExpiry(raw string, now time.Time) (time.Time, error) {
	if strings.HasSuffix(raw, "d") {
		var days int
		if _, err := fmt.Sscanf(strings.TrimSuffix(raw, "d"), "%d", &days); err == nil && days > 0 {
			return now.Add(time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return now.Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		if !t.After(now) {
			return time.Time{}, fmt.Errorf("--expires %q is in the past; give a future time or duration", raw)
		}
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid --expires %q; use e.g. 30d, 24h, or RFC3339", raw)
}

func (c *Context) tokensPath() string {
	return filepath.Join(c.DataDir(), tokens.FileName)
}

func (c *Context) localTokensList() int {
	set, err := tokens.Load(c.tokensPath())
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	list := set.List()
	if list == nil {
		list = []tokens.Token{}
	}
	return c.printTokensList(list)
}

func (c *Context) printTokensList(list []tokens.Token) int {
	if c.JSON {
		c.writeJSON(map[string]any{"tokens": list})
		return exit.OK
	}
	if len(list) == 0 {
		fmt.Fprintln(c.Env.Stdout, "No tokens yet. Create one with: onq tokens create <name> --scopes read,run")
		return exit.OK
	}
	tw := tabwriter.NewWriter(c.Env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSCOPES\tWORKFLOWS\tEXPIRES")
	for _, t := range list {
		sc := make([]string, len(t.Scopes))
		for i, s := range t.Scopes {
			sc[i] = string(s)
		}
		wfs := "all"
		if len(t.Workflows) > 0 {
			wfs = strings.Join(t.Workflows, ",")
		}
		exp := "never"
		if t.ExpiresAt != nil {
			exp = t.ExpiresAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", out.Line(t.ID), out.Line(t.Name), out.Line(strings.Join(sc, ",")), out.Line(wfs), exp)
	}
	tw.Flush()
	return exit.OK
}

func (c *Context) localTokensCreate(name string, scopes []tokens.Scope, wfs []string, exp *time.Time) int {
	var created tokens.Token
	var plain string
	_, err := tokens.Update(c.tokensPath(), func(s *tokens.Set) error {
		var err error
		created, plain, err = s.Add(tokens.CreateOptions{
			Name:      name,
			Scopes:    scopes,
			Workflows: wfs,
			ExpiresAt: exp,
			CreatedBy: "cli",
		})
		return err
	})
	if err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	if c.JSON {
		c.writeJSON(map[string]any{"token": created, "plaintext": plain})
		return exit.OK
	}
	fmt.Fprintf(c.Env.Stdout, "Created token %s (%s). Save it now — it will not be shown again:\n%s\n", created.Name, created.ID, plain)
	return exit.OK
}

func (c *Context) localTokensRevoke(idOrName string) int {
	var revoked tokens.Token
	_, err := tokens.Update(c.tokensPath(), func(s *tokens.Set) error {
		var err error
		revoked, err = s.Revoke(idOrName)
		return err
	})
	if errors.Is(err, tokens.ErrNotFound) {
		c.writeCLIError(0, "NOT_FOUND", fmt.Sprintf("no token %q", idOrName))
		return exit.NotFound
	}
	if err != nil {
		c.writeCLIError(0, "ERROR", err.Error())
		return exit.Error
	}
	if c.JSON {
		c.writeJSON(map[string]any{"id": revoked.ID, "name": revoked.Name, "revoked": true})
		return exit.OK
	}
	fmt.Fprintf(c.Env.Stdout, "Revoked token %s (%s).\n", revoked.Name, revoked.ID)
	return exit.OK
}

func (c *Context) remoteTokensList(rc *remoteClient) int {
	resp, data, err := rc.do(context.Background(), http.MethodGet, "/api/v1/tokens", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	var parsed struct {
		Tokens []tokens.Token `json:"tokens"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		fmt.Fprintf(c.Env.Stderr, "onq: %v\n", err)
		return exit.Error
	}
	return c.printTokensList(parsed.Tokens)
}

func (c *Context) remoteTokensCreate(rc *remoteClient, name string, scopes []tokens.Scope, wfs []string, exp *time.Time) int {
	body := map[string]any{
		"name":      name,
		"scopes":    scopes,
		"workflows": wfs,
	}
	if exp != nil {
		body["expires_at"] = exp.UTC().Format(time.RFC3339)
	}
	resp, data, err := rc.do(context.Background(), http.MethodPost, "/api/v1/tokens", body, nil)
	if err != nil || resp.StatusCode != http.StatusCreated {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
		return exit.OK
	}
	var parsed struct {
		Token     tokens.Token `json:"token"`
		Plaintext string       `json:"plaintext"`
	}
	_ = json.Unmarshal(data, &parsed)
	fmt.Fprintf(c.Env.Stdout, "Created token %s (%s). Save it now — it will not be shown again:\n%s\n", out.Line(parsed.Token.Name), out.Line(parsed.Token.ID), out.Line(parsed.Plaintext))
	return exit.OK
}

func (c *Context) remoteTokensRevoke(rc *remoteClient, idOrName string) int {
	resp, data, err := rc.do(context.Background(), http.MethodDelete, "/api/v1/tokens/"+url.PathEscape(idOrName), nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return c.remoteErr(resp, data, err)
	}
	if c.JSON {
		fmt.Fprintln(c.Env.Stdout, strings.TrimSpace(string(data)))
		return exit.OK
	}
	fmt.Fprintf(c.Env.Stdout, "Revoked token %s.\n", idOrName)
	return exit.OK
}
