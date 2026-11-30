package triggers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
		if _, err := s.pollOnce(ctx, wf); err != nil && ctx.Err() == nil {
			s.log.Log("poll-failed", "workflow", wf.Slug, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.clock.After(wf.Trigger.Every):
		}
	}
}

// pollOnce fetches once and fires one run per item not seen before, in the
// order the list gives them; it returns how many it fired. A failed fetch
// marks nothing seen. The first poll of a workflow fires nothing.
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
	for i, item := range items {
		hashes[i] = itemHash(item)
		byHash[hashes[i]] = item
	}
	fresh, err := s.opts.DB.PollSeen(wf.Slug, hashes, s.clock.Now())
	if err != nil {
		return 0, fmt.Errorf("history: %v", err)
	}
	if len(fresh) > 0 {
		s.log.Log("polled", "workflow", wf.Slug, "items", len(items), "new", len(fresh))
	}
	for _, h := range fresh {
		s.fire(wf, workflow.Poll, map[string]any{"item": byHash[h]})
	}
	return len(fresh), nil
}

// itemHash is how a poll knows an item: the SHA-256 of its JSON, with map
// keys sorted. An item that changes in any way is a new item.
func itemHash(item any) string {
	b, err := steps.MarshalJSON(item)
	if err != nil {
		b = []byte(fmt.Sprint(item))
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
