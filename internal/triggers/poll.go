package triggers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/Lipford-Dutch/onq/internal/steps"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// maxPollWait bounds one fetch, so a hung server cannot stall a poll.
const maxPollWait = time.Minute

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
