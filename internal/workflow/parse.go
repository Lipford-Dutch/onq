package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Lipford-Dutch/onq/internal/out"
	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/steps"
)

// Names used in the format.
var (
	nameRule    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	hookPath    = regexp.MustCompile(`^/hooks/[A-Za-z0-9._~-]+(/[A-Za-z0-9._~-]+)*$`)
	topKeys     = []string{"catch_up", "enabled", "name", "on", "on_failure", "overlap", "steps"}
	overlaps    = []string{OverlapSkip, OverlapQueue, OverlapAllow}
	triggerKeys = []string{Poll, Run, Schedule, Webhook}
	runStatuses = []string{"failed", "ok", "skipped", "cancelled"}
	commonKeys  = []string{"for_each", "if", "max_parallel", "name", "retry", "timeout"}
)

// Limits on the keys whose shape M1 checks and later milestones act on.
const (
	maxAttempts  = 10
	minPollEvery = 10 * time.Second
)

// LoadFile reads and parses one workflow file. A file that cannot be read
// is one Error; the Workflow is never nil.
func LoadFile(path string, store secrets.Store) (*Workflow, []Error) {
	src, err := os.ReadFile(path)
	if err != nil {
		file := filepath.Base(path)
		return &Workflow{File: file, Slug: Slug(file)}, []Error{{File: file, Message: "cannot read the file: " + unwrapPath(err)}}
	}
	return Parse(filepath.Base(path), src, store)
}

func unwrapPath(err error) string {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

// Parse parses and validates one workflow. It returns every error in the
// file, in file order; the Workflow is usable only when there are none.
func Parse(file string, src []byte, store secrets.Store) (*Workflow, []Error) {
	if store == nil {
		store = secrets.FromEnv(nil)
	}
	sum := sha256.Sum256(src)
	p := &parser{file: file, store: store, wf: &Workflow{
		File: file,
		Slug: Slug(file),
		YAML: string(src),
		Hash: hex.EncodeToString(sum[:]),
	}}
	root, perrs := decodeYAML(src)
	p.root = root
	for _, e := range perrs {
		step, field := p.locate(e.path)
		p.errs = append(p.errs, Error{File: file, Step: step, Field: field, Line: e.line, Message: e.message})
	}
	if root != nil {
		p.workflow(root)
	}
	sortErrors(p.errs)
	if p.errs == nil {
		p.errs = []Error{}
	}
	return p.wf, p.errs
}

type parser struct {
	file  string
	store secrets.Store
	root  *steps.Node
	wf    *Workflow
	errs  []Error
}

// add records an error; step may be "".
func (p *parser) add(step, field string, line int, format string, a ...any) {
	p.errs = append(p.errs, Error{File: p.file, Step: step, Field: field, Line: line, Message: fmt.Sprintf(format, a...)})
}

// locate names the step and field a decode path points into.
func (p *parser) locate(path []string) (step, field string) {
	if len(path) >= 2 && (path[0] == "steps" || path[0] == "on_failure") && p.root != nil && p.root.Kind == steps.MapNode {
		var i int
		if list := p.root.Map[path[0]]; list != nil && list.Kind == steps.ListNode {
			if _, err := fmt.Sscanf(path[1], "[%d]", &i); err == nil && i < len(list.List) {
				if name := stepName(list.List[i]); name != "" {
					return name, joinPath(path[2:])
				}
			}
		}
	}
	return "", joinPath(path)
}

// stepName returns the literal name of a step node, or "".
func stepName(n *steps.Node) string {
	if n.Kind != steps.MapNode {
		return ""
	}
	if v, ok := n.Map["name"]; ok {
		if s, ok := v.Value.(string); ok {
			return s
		}
	}
	return ""
}

func (p *parser) workflow(root *steps.Node) {
	if root.Kind != steps.MapNode {
		p.add("", "", root.Line, "a workflow is a map with name, on and steps")
		return
	}
	for _, k := range root.Keys {
		if !contains(topKeys, k) {
			p.add("", k, root.Map[k].Line, "unknown key %q%s; a workflow has name, on and steps, and may have enabled, on_failure, overlap and catch_up", k, steps.Suggest(k, topKeys))
		}
	}
	if n, ok := root.Map["name"]; !ok {
		p.add("", "name", root.Line, "is required: a short title for the workflow")
	} else if s, ok := n.Value.(string); !ok || n.Kind != steps.ScalarNode || strings.TrimSpace(s) == "" {
		p.add("", "name", n.Line, "must be text that is not empty")
	} else if out.FirstRefusedInName(strings.TrimSpace(s)) == "" && out.Blank(s) {
		p.add("", "name", n.Line, "must be text that shows something: it holds only characters with nothing to see")
	} else if c := out.FirstRefusedInName(strings.TrimSpace(s)); c != "" {
		// Space around the name (a block scalar's line end) is dropped;
		// inside it, control, bidirectional and invisible characters are not.
		p.add("", "name", n.Line, "holds a control, bidirectional or invisible character (%s); use plain text", c)
	} else {
		p.wf.Name = strings.TrimSpace(s)
	}
	if n, ok := root.Map["enabled"]; ok {
		if b, ok := n.Value.(bool); !ok || n.Kind != steps.ScalarNode {
			p.add("", "enabled", n.Line, "must be true or false")
		} else {
			p.wf.Disabled = !b
		}
	}
	if n, ok := root.Map["on"]; ok {
		p.trigger(n)
	} else {
		p.add("", "on", root.Line, "is required: add one trigger under on: schedule, webhook, poll or run")
	}
	var sc *scope
	if n, ok := root.Map["steps"]; ok {
		sc = p.steps(n)
	} else {
		p.add("", "steps", root.Line, "is required: a list of steps")
	}
	if n, ok := root.Map["on_failure"]; ok {
		p.onFailureSteps(n, sc)
	}
	p.wf.Overlap = DefaultOverlap(p.wf.Trigger.Kind)
	if n, ok := root.Map["overlap"]; ok {
		if s, ok := n.Value.(string); ok && n.Kind == steps.ScalarNode && contains(overlaps, s) {
			p.wf.Overlap = s
		} else {
			p.add("", "overlap", n.Line, "must be skip, queue or allow")
		}
	}
	if n, ok := root.Map["catch_up"]; ok {
		if b, ok := n.Value.(bool); !ok || n.Kind != steps.ScalarNode {
			p.add("", "catch_up", n.Line, "must be true or false")
		} else if b && p.wf.Trigger.Kind != "" && p.wf.Trigger.Kind != Schedule {
			p.add("", "catch_up", n.Line, "only applies to a schedule trigger")
		} else {
			p.wf.CatchUp = b
		}
	}
}

func (p *parser) trigger(on *steps.Node) {
	if on.Kind != steps.MapNode || len(on.Keys) == 0 {
		p.add("", "on", on.Line, "must be a map with one trigger: schedule, webhook, poll or run")
		return
	}
	var kinds []string
	for _, k := range on.Keys {
		if !contains(triggerKeys, k) {
			p.add("", "on."+k, on.Map[k].Line, "unknown trigger %q%s; use schedule, webhook, poll or run", k, steps.Suggest(k, triggerKeys))
			continue
		}
		kinds = append(kinds, k)
	}
	if len(kinds) > 1 {
		p.add("", "on."+kinds[1], on.Map[kinds[1]].Line, "a workflow has exactly one trigger; on has %s", steps.JoinWords(kinds, "and"))
		return
	}
	if len(kinds) == 0 {
		return
	}
	kind := kinds[0]
	n := on.Map[kind]
	field := "on." + kind
	t := &p.wf.Trigger
	t.Kind = kind
	switch kind {
	case Schedule:
		p.fieldErrs("", field, steps.CheckMap(n, map[string]steps.Field{
			"cron": {Type: steps.Text, Required: true}, "timezone": {Type: steps.Text},
		}), "schedule: {cron: \"0 9 * * *\"}")
		if n.Kind != steps.MapNode {
			return
		}
		if c := p.literal(field+".cron", n.Map["cron"]); c != "" {
			t.Cron = c
			cron, msg := parseCron(c)
			if msg != "" {
				p.add("", field+".cron", n.Map["cron"].Line, "%s", msg)
			}
			t.Schedule = cron
		}
		t.Location = time.Local
		if tz := p.literal(field+".timezone", n.Map["timezone"]); tz != "" {
			t.Timezone = tz
			if loc, err := time.LoadLocation(tz); err != nil || tz == "Local" {
				p.add("", field+".timezone", n.Map["timezone"].Line, "%q is not a time zone; use a name like Europe/Paris or UTC", tz)
			} else {
				t.Location = loc
			}
		}
	case Webhook:
		p.fieldErrs("", field, steps.CheckMap(n, map[string]steps.Field{
			"path": {Type: steps.Text, Required: true}, "secret": {Type: steps.Text}, "signature": {Type: steps.Map}, "respond": {Type: steps.Map}, "dedupe": {Type: steps.Any},
		}), "webhook: {path: /hooks/new-lead}")
		if n.Kind != steps.MapNode {
			return
		}
		if path := p.literal(field+".path", n.Map["path"]); path != "" {
			t.Path = path
			if !hookPath.MatchString(path) {
				p.add("", field+".path", n.Map["path"].Line, "%q must start with /hooks/ and use only letters, digits, . _ ~ - and /", path)
			}
		}
		if secNode := n.Map["secret"]; secNode != nil && secNode.Kind == steps.ScalarNode {
			if raw, ok := secNode.Value.(string); ok && strings.Contains(strings.ReplaceAll(raw, "$${", ""), "${") {
				p.add("", field+".secret", secNode.Line, "write the secret's name, like hook_token, not ${secrets.hook_token}")
			} else if s := p.literal(field+".secret", secNode); s != "" {
				t.Secret = s
				if _, ok := p.store.Get(s); !ok {
					p.add("", field+".secret", secNode.Line, "secret %q is not defined", s)
				}
			}
		}
		if sig, ok := n.Map["signature"]; ok {
			t.Signature = p.webhookSignature(field+".signature", sig)
			if t.Secret == "" && n.Map["secret"] == nil {
				p.add("", field+".signature", sig.Line, "requires secret to be set on the webhook trigger")
			}
		}
		if resp, ok := n.Map["respond"]; ok {
			t.Respond = p.webhookRespond(field+".respond", resp)
		}
		if d, ok := n.Map["dedupe"]; ok {
			p.expressions("", field+".dedupe", d, &scope{roots: []string{"trigger"}, self: -1, secrets: p.store})
			if _, broken := d.Expr.(brokenExpr); broken {
				// already reported
			} else if tmpl, _ := d.Expr.(*Template); tmpl == nil {
				p.add("", field+".dedupe", d.Line, "must be an expression that identifies a delivery, like ${trigger.headers['webhook-id']}")
			} else if typ := d.ExprType; typ == steps.Map || typ == steps.List || typ == steps.Null {
				p.add("", field+".dedupe", d.Line, "must give text, a number or true or false, not %s", typ.Word())
			}
			t.Dedupe = d
		}
	case Poll:
		p.fieldErrs("", field, steps.CheckMap(n, map[string]steps.Field{
			"url": {Type: steps.Text, Required: true}, "headers": {Type: steps.TextMap},
			"every": {Type: steps.Text, Required: true}, "items": {Type: steps.Any, Required: true}, "key": {Type: steps.Any}, "cursor": {Type: steps.Map},
		}), "")
		if n.Kind != steps.MapNode {
			return
		}
		urlRoots := []string{"secrets"}
		if cur, ok := n.Map["cursor"]; ok {
			urlRoots = []string{"secrets", "cursor"}
			t.Cursor = p.pollCursor(field+".cursor", cur)
		}
		sec := &scope{roots: urlRoots, self: -1, secrets: p.store}
		if u, ok := n.Map["url"]; ok {
			p.expressions("", field+".url", u, sec)
			t.URL = u
		}
		if h, ok := n.Map["headers"]; ok {
			p.expressions("", field+".headers", h, sec)
			t.Headers = h
		}
		if e := p.literal(field+".every", n.Map["every"]); e != "" {
			d, err := time.ParseDuration(e)
			switch {
			case err != nil:
				p.add("", field+".every", n.Map["every"].Line, "%q is not a duration; write it like 30s, 5m or 1h", e)
			case d < minPollEvery:
				p.add("", field+".every", n.Map["every"].Line, "must be at least %s", minPollEvery)
			}
			t.Every = d
		}
		if it, ok := n.Map["items"]; ok {
			p.expressions("", field+".items", it, &scope{roots: []string{"response"}, self: -1, secrets: p.store})
			if _, broken := it.Expr.(brokenExpr); broken {
				// already reported
			} else if t, _ := it.Expr.(*Template); t == nil || !t.whole {
				p.add("", field+".items", it.Line, "must be one expression that picks a list from the response, like ${response.body.items}")
			} else if typ := it.ExprType; typ != steps.List && typ != steps.Any {
				p.add("", field+".items", it.Line, "must give a list, not %s", typ.Word())
			}
			t.Items = it
		}
		if k, ok := n.Map["key"]; ok {
			p.expressions("", field+".key", k, &scope{roots: []string{"item"}, self: -1, secrets: p.store})
			if _, broken := k.Expr.(brokenExpr); broken {
				// already reported
			} else if t, _ := k.Expr.(*Template); t == nil {
				p.add("", field+".key", k.Line, "must be an expression that tells one item from another, like ${item.id}")
			} else if typ := k.ExprType; typ == steps.Map || typ == steps.List || typ == steps.Null {
				p.add("", field+".key", k.Line, "must give text, a number or true or false, not %s", typ.Word())
			}
			t.Key = k
		}
	case Run:
		p.fieldErrs("", field, steps.CheckMap(n, map[string]steps.Field{
			"status": {Type: steps.Text, Required: true}, "workflows": {Type: steps.TextList},
		}), "run: {status: failed}")
		if n.Kind != steps.MapNode {
			return
		}
		if st := p.literal(field+".status", n.Map["status"]); st != "" {
			if !contains(runStatuses, st) {
				p.add("", field+".status", n.Map["status"].Line, "%q is not a run status; use failed, ok, skipped or cancelled", st)
			} else {
				t.RunStatus = st
			}
		}
		if wfs, ok := n.Map["workflows"]; ok && wfs.Kind == steps.ListNode {
			for i, item := range wfs.List {
				s := p.literal(fmt.Sprintf("%s.workflows[%d]", field, i), item)
				if s != "" {
					t.RunWorkflows = append(t.RunWorkflows, s)
				}
			}
		}
	}
}

func (p *parser) webhookSignature(field string, n *steps.Node) *WebhookSignature {
	if n.Kind != steps.MapNode {
		return nil
	}
	p.fieldErrs("", field, steps.CheckMap(n, map[string]steps.Field{
		"scheme":    {Type: steps.Text, Required: true},
		"header":    {Type: steps.Text},
		"prefix":    {Type: steps.Text},
		"encoding":  {Type: steps.Text},
		"tolerance": {Type: steps.Text},
	}), "")
	scheme := p.literal(field+".scheme", n.Map["scheme"])
	if scheme == "" {
		return nil
	}
	sig := &WebhookSignature{Scheme: scheme}
	switch scheme {
	case SigHMACSHA256:
		sig.Encoding = "hex"
		if h, ok := n.Map["header"]; !ok {
			p.add("", field+".header", n.Line, "is required for hmac-sha256, e.g. X-Hub-Signature-256")
		} else {
			sig.Header = p.literal(field+".header", h)
		}
		if pref, ok := n.Map["prefix"]; ok {
			sig.Prefix = p.literal(field+".prefix", pref)
		}
		if enc, ok := n.Map["encoding"]; ok {
			e := p.literal(field+".encoding", enc)
			if e != "" && e != "hex" && e != "base64" {
				p.add("", field+".encoding", enc.Line, "%q must be hex or base64", e)
			} else if e != "" {
				sig.Encoding = e
			}
		}
		if tol, ok := n.Map["tolerance"]; ok {
			p.add("", field+".tolerance", tol.Line, "only applies to standard-webhooks")
		}
	case SigStandardWebhook:
		sig.Tolerance = DefaultSignatureTolerance
		if tol, ok := n.Map["tolerance"]; ok {
			if d := p.duration("", field+".tolerance", tol); d > 0 {
				sig.Tolerance = d
			}
		}
		for _, k := range []string{"header", "prefix", "encoding"} {
			if v, ok := n.Map[k]; ok {
				p.add("", field+"."+k, v.Line, "only applies to hmac-sha256")
			}
		}
	default:
		p.add("", field+".scheme", n.Map["scheme"].Line, "%q is not a signature scheme; use hmac-sha256 or standard-webhooks", scheme)
		return nil
	}
	return sig
}

func (p *parser) webhookRespond(field string, n *steps.Node) *WebhookRespond {
	if n.Kind != steps.MapNode {
		return nil
	}
	p.fieldErrs("", field, steps.CheckMap(n, map[string]steps.Field{
		"mode":    {Type: steps.Text, Required: true},
		"timeout": {Type: steps.Text},
	}), "respond: {mode: sync, timeout: 10s}")
	mode := p.literal(field+".mode", n.Map["mode"])
	if mode == "" {
		return nil
	}
	resp := &WebhookRespond{Mode: mode}
	switch mode {
	case RespondAsync:
		if tol, ok := n.Map["timeout"]; ok {
			p.add("", field+".timeout", tol.Line, "only applies with mode: sync")
		}
	case RespondSync:
		resp.Timeout = DefaultRespondTimeout
		if tol, ok := n.Map["timeout"]; ok {
			if d := p.duration("", field+".timeout", tol); d > 0 {
				if d > MaxRespondTimeout {
					p.add("", field+".timeout", tol.Line, "must be at most %s", MaxRespondTimeout)
				} else {
					resp.Timeout = d
				}
			}
		}
	default:
		p.add("", field+".mode", n.Map["mode"].Line, "%q is not a respond mode; use async or sync", mode)
		return nil
	}
	return resp
}

func (p *parser) pollCursor(field string, n *steps.Node) *PollCursor {
	if n.Kind != steps.MapNode {
		return nil
	}
	p.fieldErrs("", field, steps.CheckMap(n, map[string]steps.Field{
		"start": {Type: steps.Text},
		"next":  {Type: steps.Any, Required: true},
		"more":  {Type: steps.Any},
	}), `cursor: {start: "0", next: "${item.id}", more: "${response.body.has_more}"}`)
	cur := &PollCursor{}
	if st, ok := n.Map["start"]; ok {
		p.expressions("", field+".start", st, &scope{roots: []string{"secrets"}, self: -1, secrets: p.store})
		cur.Start = st
	}
	if nx, ok := n.Map["next"]; ok {
		sc := &scope{roots: []string{"item", "response"}, self: -1, secrets: p.store}
		p.expressions("", field+".next", nx, sc)
		if _, broken := nx.Expr.(brokenExpr); broken {
			// already reported
		} else if tmpl, _ := nx.Expr.(*Template); tmpl == nil {
			p.add("", field+".next", nx.Line, "must be an expression giving the next cursor, like ${item.id} or ${response.body.next_cursor}")
		} else if typ := nx.ExprType; typ == steps.Map || typ == steps.List || typ == steps.Null {
			p.add("", field+".next", nx.Line, "must give text, a number or true or false, not %s", typ.Word())
		}
		cur.Next = nx
		cur.NextUsesItem = sc.usedItem
	}
	if mo, ok := n.Map["more"]; ok {
		p.expressions("", field+".more", mo, &scope{roots: []string{"response"}, self: -1, secrets: p.store})
		if _, broken := mo.Expr.(brokenExpr); broken {
			// already reported
		} else if tmpl, _ := mo.Expr.(*Template); tmpl == nil || !tmpl.whole {
			p.add("", field+".more", mo.Line, "must be one expression that gives true or false, like ${response.body.has_more}")
		} else if typ := mo.ExprType; typ != steps.Bool && typ != steps.Any {
			p.add("", field+".more", mo.Line, "must give true or false, not %s", typ.Word())
		}
		cur.More = mo
	}
	return cur
}

// literal returns the text of n, reporting an error when n holds an
// expression; fields that take one say so.
func (p *parser) literal(field string, n *steps.Node) string {
	if n == nil {
		return ""
	}
	s, ok := n.Value.(string)
	if !ok || n.Kind != steps.ScalarNode {
		return ""
	}
	if strings.Contains(strings.ReplaceAll(s, "$${", ""), "${") {
		p.add("", field, n.Line, "cannot hold an expression; write the value out")
		return ""
	}
	return strings.ReplaceAll(s, "$${", "${")
}

// fieldErrs records a kind's or a section's FieldErrors under prefix. A
// shape hint, when given, is added to a "must be a map" error.
func (p *parser) fieldErrs(step, prefix string, errs []steps.FieldError, hint string) {
	for _, e := range errs {
		field := prefix
		if e.Field != "" {
			if strings.HasPrefix(e.Field, "[") || prefix == "" {
				field += e.Field
			} else {
				field += "." + e.Field
			}
		}
		msg := e.Message
		if hint != "" && strings.HasPrefix(msg, "must be a map") {
			msg += "; write it like " + hint
		}
		p.errs = append(p.errs, Error{File: p.file, Step: step, Field: field, Line: e.Line, Message: msg})
	}
}

func (p *parser) steps(list *steps.Node) *scope {
	sc := &scope{roots: []string{"trigger", "steps", "secrets", "run"}, steps: map[string]int{}, secrets: p.store}
	if list.Kind != steps.ListNode || len(list.List) == 0 {
		p.add("", "steps", list.Line, "must be a list with at least one step")
		return sc
	}
	// First pass: names and kinds, so a step can be checked against all others.
	for i, n := range list.List {
		st := p.stepShape(i, n)
		sc.kinds = append(sc.kinds, st.Kind)
		sc.forEach = append(sc.forEach, st.ForEach != nil)
		if st.Name != "" {
			if _, dup := sc.steps[st.Name]; dup {
				p.add(st.Name, "name", n.Map["name"].Line, "step name %q is used twice; step names must be unique", st.Name)
			} else {
				sc.steps[st.Name] = i
			}
		}
		p.wf.Steps = append(p.wf.Steps, st)
	}
	for i, st := range p.wf.Steps {
		if st.Config == nil && st.If == nil && st.ForEach == nil {
			continue
		}
		sc.self = i
		label := p.label(i, st)
		if st.If != nil {
			p.condition(label, st.If, sc)
		}
		cfgScope := sc
		if st.ForEach != nil {
			p.forEach(label, st.ForEach, sc)
			cfgScope = sc.withForEach()
		}
		if st.Config != nil {
			p.expressions(label, st.Kind, st.Config, cfgScope)
			if k, ok := steps.Lookup(st.Kind); ok {
				p.fieldErrs(label, st.Kind, k.Check(st.Config), "")
			}
		}
	}
	return sc
}

func (p *parser) onFailureSteps(list *steps.Node, sc *scope) {
	if sc == nil {
		sc = &scope{roots: []string{"trigger", "steps", "secrets", "run"}, steps: map[string]int{}, secrets: p.store}
	}
	if list.Kind != steps.ListNode || len(list.List) == 0 {
		p.add("", "on_failure", list.Line, "must be a list with at least one step")
		return
	}
	offset := len(sc.kinds)
	for i, n := range list.List {
		st := p.stepShape(i, n)
		sc.kinds = append(sc.kinds, st.Kind)
		sc.forEach = append(sc.forEach, st.ForEach != nil)
		if st.Name != "" {
			if _, dup := sc.steps[st.Name]; dup {
				p.add(st.Name, "name", n.Map["name"].Line, "step name %q is used twice; step names must be unique", st.Name)
			} else {
				sc.steps[st.Name] = offset + i
			}
		}
		p.wf.OnFailure = append(p.wf.OnFailure, st)
	}
	for i, st := range p.wf.OnFailure {
		if st.Config == nil && st.If == nil && st.ForEach == nil {
			continue
		}
		sc.self = offset + i
		label := p.label(i, st)
		if st.If != nil {
			p.condition(label, st.If, sc)
		}
		cfgScope := sc
		if st.ForEach != nil {
			p.forEach(label, st.ForEach, sc)
			cfgScope = sc.withForEach()
		}
		if st.Config != nil {
			p.expressions(label, st.Kind, st.Config, cfgScope)
			if k, ok := steps.Lookup(st.Kind); ok {
				p.fieldErrs(label, st.Kind, k.Check(st.Config), "")
			}
		}
	}
}

// label is how errors name step i: its name, or its position when it has
// no usable name.
func (p *parser) label(i int, st *Step) string {
	if st.Name != "" {
		return st.Name
	}
	return fmt.Sprintf("#%d", i+1)
}

// stepShape checks a step's keys and common fields and returns the step.
func (p *parser) stepShape(i int, n *steps.Node) *Step {
	st := &Step{Line: n.Line}
	label := fmt.Sprintf("#%d", i+1)
	if n.Kind != steps.MapNode {
		p.add(label, "", n.Line, "a step is a map with name and one of %s", steps.JoinWords(steps.Names(), "or"))
		return st
	}
	if v, ok := n.Map["name"]; !ok {
		p.add(label, "name", n.Line, "is required: a lowercase name like post_message")
	} else if s, ok := v.Value.(string); !ok || v.Kind != steps.ScalarNode {
		p.add(label, "name", v.Line, "must be text")
	} else if !nameRule.MatchString(s) {
		p.add(label, "name", v.Line, "%q must be lowercase letters, digits and _, starting with a letter", s)
	} else {
		st.Name, label = s, s
	}
	kinds := steps.Names()
	var found []string
	for _, k := range n.Keys {
		switch {
		case contains(commonKeys, k):
		case contains(kinds, k):
			found = append(found, k)
		default:
			all := append(append([]string(nil), commonKeys...), kinds...)
			p.add(label, k, n.Map[k].Line, "unknown key %q%s; a step has name, if, for_each, max_parallel, retry, timeout and one of %s", k, steps.Suggest(k, all), steps.JoinWords(kinds, "or"))
		}
	}
	switch len(found) {
	case 0:
		p.add(label, "", n.Line, "has no kind; add one of %s", steps.JoinWords(kinds, "or"))
	case 1:
		st.Kind, st.Config = found[0], n.Map[found[0]]
	default:
		p.add(label, found[1], n.Map[found[1]].Line, "a step has exactly one kind; this one has %s", steps.JoinWords(found, "and"))
	}
	if v, ok := n.Map["if"]; ok {
		st.If = v
	}
	if v, ok := n.Map["for_each"]; ok {
		st.ForEach = v
		if st.Kind != "" {
			if k, ok := steps.Lookup(st.Kind); ok {
				if nf, ok := k.(steps.NoForEacher); ok && nf.NoForEach() {
					p.add(label, "for_each", v.Line, "cannot be used on a %s step", st.Kind)
				}
			}
		}
	}
	if v, ok := n.Map["max_parallel"]; ok {
		if st.ForEach == nil {
			p.add(label, "max_parallel", v.Line, "only applies with for_each")
		} else if mp, ok := v.Value.(int64); !ok || v.Kind != steps.ScalarNode {
			p.add(label, "max_parallel", v.Line, "must be a whole number from 1 to %d", MaxForEachParallel)
		} else if mp < 1 || mp > MaxForEachParallel {
			p.add(label, "max_parallel", v.Line, "must be from 1 to %d", MaxForEachParallel)
		} else {
			st.MaxParallel = int(mp)
		}
	}
	if v, ok := n.Map["retry"]; ok {
		st.Retry = p.retry(label, v)
	}
	if v, ok := n.Map["timeout"]; ok {
		st.Timeout = p.duration(label, "timeout", v)
	}
	return st
}

func (p *parser) retry(label string, n *steps.Node) *Retry {
	p.fieldErrs(label, "retry", steps.CheckMap(n, map[string]steps.Field{
		"attempts": {Type: steps.Int, Required: true}, "delay": {Type: steps.Text},
		"backoff": {Type: steps.Text}, "max_delay": {Type: steps.Text},
	}), "retry: {attempts: 3, delay: 10s}")
	if n.Kind != steps.MapNode {
		return nil
	}
	r := &Retry{Delay: DefaultDelay, Backoff: Fixed, MaxDelay: DefaultMaxDelay}
	if a, ok := n.Map["attempts"]; ok {
		if v, ok := a.Value.(int64); ok {
			if v < 1 || v > maxAttempts {
				p.add(label, "retry.attempts", a.Line, "must be from 1 to %d", maxAttempts)
			}
			r.Attempts = int(v)
		}
	}
	if d, ok := n.Map["delay"]; ok {
		r.Delay = p.duration(label, "retry.delay", d)
	}
	if b, ok := n.Map["backoff"]; ok {
		if s, ok := b.Value.(string); ok && (s == Fixed || s == Exponential) {
			r.Backoff = s
		} else if ok {
			p.add(label, "retry.backoff", b.Line, "%q is not a backoff; write fixed or exponential", s)
		}
	}
	if m, ok := n.Map["max_delay"]; ok {
		if r.Backoff != Exponential {
			p.add(label, "retry.max_delay", m.Line, "only applies with backoff: exponential")
		}
		if r.MaxDelay = p.duration(label, "retry.max_delay", m); r.MaxDelay > 0 && r.MaxDelay < r.Delay {
			p.add(label, "retry.max_delay", m.Line, "is shorter than delay")
		}
	}
	return r
}

// duration parses a literal duration field such as 30s.
func (p *parser) duration(label, field string, n *steps.Node) time.Duration {
	s, ok := n.Value.(string)
	if !ok || n.Kind != steps.ScalarNode {
		p.add(label, field, n.Line, "must be a duration like 30s, 5m or 1h")
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		p.add(label, field, n.Line, "%q is not a duration; write it like 30s, 5m or 1h", s)
		return 0
	}
	return d
}

// condition checks an if: true, false, or one expression that gives true
// or false.
func (p *parser) condition(label string, n *steps.Node, sc *scope) {
	if _, ok := n.Value.(bool); ok && n.Kind == steps.ScalarNode {
		return
	}
	s, ok := n.Value.(string)
	if !ok || n.Kind != steps.ScalarNode {
		p.add(label, "if", n.Line, "must be one expression that gives true or false, like ${steps.check.exit_code == 0}")
		return
	}
	before := len(p.errs)
	p.expressions(label, "if", n, sc)
	if len(p.errs) > before {
		return
	}
	t, _ := n.Expr.(*Template)
	if t == nil || !t.whole {
		p.add(label, "if", n.Line, "must be one expression that gives true or false, like ${steps.check.exit_code == 0}; %q is text", s)
		return
	}
	if n.ExprType != steps.Bool && n.ExprType != steps.Any {
		p.add(label, "if", n.Line, "must give true or false, but this expression gives %s", n.ExprType.Word())
	}
}

// forEach checks a for_each: a literal YAML list (bounded by MaxForEachItems)
// or one expression that gives a list.
func (p *parser) forEach(label string, n *steps.Node, sc *scope) {
	switch n.Kind {
	case steps.ListNode:
		if len(n.List) > MaxForEachItems {
			p.add(label, "for_each", n.Line, "has %d items; at most %d are allowed", len(n.List), MaxForEachItems)
		}
		p.expressions(label, "for_each", n, sc)
	case steps.ScalarNode:
		s, ok := n.Value.(string)
		if !ok {
			p.add(label, "for_each", n.Line, "must be a list or one expression that gives a list, like ${trigger.body.items}")
			return
		}
		before := len(p.errs)
		p.expressions(label, "for_each", n, sc)
		if len(p.errs) > before {
			return
		}
		t, _ := n.Expr.(*Template)
		if t == nil || !t.whole {
			p.add(label, "for_each", n.Line, "must be a list or one expression that gives a list, like ${trigger.body.items}; %q is text", s)
			return
		}
		if n.ExprType != steps.List && n.ExprType != steps.Any {
			p.add(label, "for_each", n.Line, "must give a list, not %s", n.ExprType.Word())
		}
	default:
		p.add(label, "for_each", n.Line, "must be a list or one expression that gives a list, like ${trigger.body.items}")
	}
}

// expressions compiles every string under n that holds ${...}.
func (p *parser) expressions(label, field string, n *steps.Node, sc *scope) {
	switch n.Kind {
	case steps.MapNode:
		for _, k := range n.Keys {
			p.expressions(label, field+"."+k, n.Map[k], sc)
		}
	case steps.ListNode:
		for i, item := range n.List {
			p.expressions(label, fmt.Sprintf("%s[%d]", field, i), item, sc)
		}
	case steps.ScalarNode:
		s, ok := n.Value.(string)
		if !ok {
			return
		}
		t, typ, msgs := compileString(s, sc)
		for _, m := range msgs {
			p.add(label, field, n.Line, "%s", m)
		}
		switch {
		case len(msgs) > 0:
			// Mark the value as unknown so kinds do not also check it as text.
			n.Expr, n.ExprType = brokenExpr{}, steps.Any
		case t != nil:
			n.Expr, n.ExprType = t, typ
		default:
			n.Value = strings.ReplaceAll(s, "$${", "${")
		}
	}
}

// brokenExpr marks a string whose expression did not compile.
type brokenExpr struct{}

// Broken tells a step kind the mistake has been reported already.
func (brokenExpr) Broken() {}

func contains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}
