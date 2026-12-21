package triggers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// maxPollWait bounds one fetch, so a hung server cannot stall a poll.
const maxPollWait = time.Minute

// maxPollPages bounds how many pages a cursor-based poll fetches in one tick.
const maxPollPages = 20

// poll fetches wf's URL now and then every interval until ctx is done.
func (s *Service) poll(ctx context.Context, wf *workflow.Workflow) {
	for {
		_, err := s.pollOnce(ctx, wf)
		if ctx.Err() == nil {
			now := s.clock.Now()
			s.recordPoll(wf.Slug, now, err, now.Add(wf.Trigger.Every))
			if err != nil {
				s.log.Log("poll-failed", "workflow", wf.Slug, "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.clock.After(wf.Trigger.Every):
		}
	}
}

// pollOnce fetches once and fires one run per item not seen before, in the
// order the list gives them; it returns how many it fired. An item is
// marked seen only once its run has fired, so a failed fetch, or an item
// the overlap rule turns away, is offered again next time. The first poll
// of a workflow fires nothing.
func (s *Service) pollOnce(ctx context.Context, wf *workflow.Workflow) (int, error) {
	t := wf.Trigger
	if t.Cursor != nil {
		return s.pollWithCursor(ctx, wf)
	}
	vars := workflow.Vars{Secrets: s.secrets()}
	url, err := workflow.Resolve(ctx, t.URL, vars)
	if err != nil {
		return 0, fmt.Errorf("url: %v", err)
	}
	in := map[string]any{"url": url}
	if t.Headers != nil {
		if in["headers"], err = workflow.Resolve(ctx, t.Headers, vars); err != nil {
			return 0, fmt.Errorf("headers: %v", err)
		}
	}
	http, _ := steps.Lookup("http")
	fctx, cancel := context.WithTimeout(ctx, min(t.Every, maxPollWait))
	defer cancel()
	response, err := http.Run(fctx, in)
	if err != nil {
		return 0, err
	}
	vars.Response = response
	v, err := workflow.Resolve(ctx, t.Items, vars)
	if err != nil {
		return 0, fmt.Errorf("items: %v", err)
	}
	items, ok := v.([]any)
	if !ok {
		return 0, fmt.Errorf("items: %s gave %T, not a list", t.Items.Value, v)
	}
	byHash := map[string]any{}
	hashes := make([]string, len(items))
	keySrc := ""
	if t.Key != nil {
		keySrc, _ = t.Key.Value.(string)
	}
	for i, item := range items {
		id := item
		if t.Key != nil {
			if id, err = itemKey(ctx, t.Key, item); err != nil {
				return 0, fmt.Errorf("key: item %d: %v", i+1, err)
			}
		}
		hashes[i] = itemHash(id)
		if _, dup := byHash[hashes[i]]; !dup {
			byHash[hashes[i]] = item
		}
	}
	fresh, err := s.opts.DB.PollSeen(wf.Slug, keySrc, hashes, s.clock.Now())
	if err != nil {
		return 0, fmt.Errorf("history: %v", err)
	}
	if len(fresh) > 0 {
		s.log.Log("polled", "workflow", wf.Slug, "items", len(items), "new", len(fresh))
	}
	fired := 0
	for _, h := range fresh {
		if _, err := s.runner.Fire(wf, workflow.Poll, map[string]any{"item": byHash[h]}); err != nil {
			// Not marked seen: this item and the ones after it are offered
			// again by the next poll.
			if !errors.Is(err, ErrBusy) && !errors.Is(err, ErrQueueFull) && !errors.Is(err, ErrStopping) {
				s.log.Log("fire-failed", "workflow", wf.Slug, "trigger", workflow.Poll, "error", err)
			}
			break
		}
		fired++
		if err := s.opts.DB.MarkSeen(wf.Slug, h, s.clock.Now()); err != nil {
			return fired, fmt.Errorf("history: %v", err)
		}
	}
	return fired, nil
}

// pollWithCursor fetches one or more pages using a persisted cursor.
// When cursor.next references item, the cursor is persisted after each fired
// item so restarts and backpressure resume cleanly without re-firing.
// When cursor.next references only response and no key is set, the number of
// fired items on the current cursor's page is persisted so a cut-short page
// resumes at the next position, and the cursor moves (dropping the count)
// once all items on the page have fired.
func (s *Service) pollWithCursor(ctx context.Context, wf *workflow.Workflow) (int, error) {
	t := wf.Trigger
	c := t.Cursor
	cursorExpr, _ := c.Next.Value.(string)
	cur, hasCur, err := s.opts.DB.PollCursor(wf.Slug, cursorExpr)
	if err != nil {
		return 0, fmt.Errorf("history: %v", err)
	}
	if !hasCur && c.Start != nil {
		v, err := workflow.Resolve(ctx, c.Start, workflow.Vars{Secrets: s.secrets()})
		if err != nil {
			return 0, fmt.Errorf("cursor.start: %v", err)
		}
		cur, _ = scalarString(v)
	}

	httpStep, _ := steps.Lookup("http")
	keySrc := ""
	if t.Key != nil {
		keySrc, _ = t.Key.Value.(string)
	}
	fired := 0
	for page := 0; page < maxPollPages; page++ {
		prevCur := cur
		vars := workflow.Vars{Secrets: s.secrets(), Cursor: cur}
		u, err := workflow.Resolve(ctx, t.URL, vars)
		if err != nil {
			return fired, fmt.Errorf("url: %v", err)
		}
		in := map[string]any{"url": u}
		if t.Headers != nil {
			if in["headers"], err = workflow.Resolve(ctx, t.Headers, vars); err != nil {
				return fired, fmt.Errorf("headers: %v", err)
			}
		}
		fctx, cancel := context.WithTimeout(ctx, min(t.Every, maxPollWait))
		response, err := httpStep.Run(fctx, in)
		cancel()
		if err != nil {
			return fired, err
		}
		vars.Response = response
		v, err := workflow.Resolve(ctx, t.Items, vars)
		if err != nil {
			return fired, fmt.Errorf("items: %v", err)
		}
		items, ok := v.([]any)
		if !ok {
			return fired, fmt.Errorf("items: %s gave %T, not a list", t.Items.Value, v)
		}
		usePosition := t.Key == nil && !c.NextUsesItem
		offset := 0
		if usePosition {
			offset, err = s.opts.DB.PollCursorOffset(wf.Slug, cursorExpr, cur)
			if err != nil {
				return fired, fmt.Errorf("history: %v", err)
			}
		}
		stopped := false
		for i, item := range items {
			if usePosition && i < offset {
				continue
			}
			var h string
			if t.Key != nil {
				id, err := itemKey(ctx, t.Key, item)
				if err != nil {
					return fired, fmt.Errorf("key: item %d: %v", i+1, err)
				}
				h = itemHash(id)
				seen, err := s.opts.DB.PollItemSeen(wf.Slug, keySrc, h, s.clock.Now())
				if err != nil {
					return fired, fmt.Errorf("history: %v", err)
				}
				if seen {
					if c.NextUsesItem {
						nextCur, err := evalCursorNext(ctx, c.Next, workflow.Vars{Item: item, Response: response}, true)
						if err != nil {
							return fired, fmt.Errorf("cursor.next: item %d: %v", i+1, err)
						}
						if err := s.opts.DB.SetPollCursor(wf.Slug, cursorExpr, nextCur, s.clock.Now()); err != nil {
							return fired, fmt.Errorf("history: %v", err)
						}
						cur = nextCur
					}
					continue
				}
			}
			var nextCur string
			if c.NextUsesItem {
				nextCur, err = evalCursorNext(ctx, c.Next, workflow.Vars{Item: item, Response: response}, true)
				if err != nil {
					return fired, fmt.Errorf("cursor.next: item %d: %v", i+1, err)
				}
			}
			if _, err := s.runner.Fire(wf, workflow.Poll, map[string]any{"item": item}); err != nil {
				if !errors.Is(err, ErrBusy) && !errors.Is(err, ErrQueueFull) && !errors.Is(err, ErrStopping) {
					s.log.Log("fire-failed", "workflow", wf.Slug, "trigger", workflow.Poll, "error", err)
				}
				stopped = true
				break
			}
			fired++
			if usePosition {
				if err := s.opts.DB.SetPollCursorOffset(wf.Slug, cursorExpr, cur, i+1, s.clock.Now()); err != nil {
					return fired, fmt.Errorf("history: %v", err)
				}
			}
			if t.Key != nil {
				if err := s.opts.DB.MarkSeen(wf.Slug, h, s.clock.Now()); err != nil {
					return fired, fmt.Errorf("history: %v", err)
				}
			}
			if c.NextUsesItem {
				if err := s.opts.DB.SetPollCursor(wf.Slug, cursorExpr, nextCur, s.clock.Now()); err != nil {
					return fired, fmt.Errorf("history: %v", err)
				}
				cur = nextCur
			}
		}
		if t.Key != nil && len(items) > 0 {
			if err := s.opts.DB.PrunePollSeen(wf.Slug, len(items)); err != nil {
				return fired, fmt.Errorf("history: %v", err)
			}
		}
		if stopped {
			break
		}
		if !c.NextUsesItem {
			nextCur, err := evalCursorNext(ctx, c.Next, workflow.Vars{Response: response}, false)
			if err != nil {
				return fired, fmt.Errorf("cursor.next: %v", err)
			}
			if nextCur != "" {
				if err := s.opts.DB.SetPollCursor(wf.Slug, cursorExpr, nextCur, s.clock.Now()); err != nil {
					return fired, fmt.Errorf("history: %v", err)
				}
				cur = nextCur
			}
		}
		if c.More == nil {
			break
		}
		mv, err := workflow.Resolve(ctx, c.More, workflow.Vars{Response: response})
		if err != nil {
			return fired, fmt.Errorf("cursor.more: %v", err)
		}
		more, ok := mv.(bool)
		if !ok {
			return fired, fmt.Errorf("cursor.more: gave %T, not true or false", mv)
		}
		if !more || cur == prevCur {
			break
		}
	}
	if fired > 0 {
		s.log.Log("polled", "workflow", wf.Slug, "new", fired)
	}
	return fired, nil
}

func evalCursorNext(ctx context.Context, expr *steps.Node, vars workflow.Vars, required bool) (string, error) {
	v, err := workflow.Resolve(ctx, expr, vars)
	if err != nil {
		return "", err
	}
	if v == nil {
		if required {
			return "", errors.New("gave null; cursor.next must give a value")
		}
		return "", nil
	}
	s, ok := scalarString(v)
	if !ok {
		return "", fmt.Errorf("gave %T; cursor.next must be text, a number or true or false", v)
	}
	return s, nil
}

func scalarString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case int64:
		return strconv.FormatInt(t, 10), true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(t), true
	default:
		return "", false
	}
}

// itemKey is what a workflow's key expression gives for an item. An item
// without one is an error: every such item would otherwise count as the same.
func itemKey(ctx context.Context, key *steps.Node, item any) (any, error) {
	v, err := workflow.Resolve(ctx, key, workflow.Vars{Item: item})
	if err != nil {
		return nil, err
	}
	switch v.(type) {
	case string, int64, float64, bool:
		return v, nil
	case nil:
		return nil, errors.New("gave null; a key must tell one item from another")
	}
	return nil, fmt.Errorf("gave %T; a key must be text, a number or true or false", v)
}

// itemHash is how a poll knows an item: the SHA-256 of the JSON, with map
// keys sorted, of its key, or of the whole item when the workflow sets no
// key, so that an item that changes in any way is a new item.
func itemHash(item any) string {
	b, err := steps.MarshalJSON(item)
	if err != nil {
		b = []byte(fmt.Sprint(item))
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
