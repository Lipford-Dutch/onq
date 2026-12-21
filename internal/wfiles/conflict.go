package wfiles

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/workflow"
)

// FolderWebhookConflict is the webhook path check for a writer that has no
// running serve to ask, such as `onq mcp serve` over stdio: it reads the
// other valid workflow files in the folder and names the first whose
// webhook path is wf's, in serve's words. Pass it to SetWebhookConflict.
func (s *Store) FolderWebhookConflict(file string, wf *workflow.Workflow) string {
	if wf == nil || wf.Trigger.Kind != workflow.Webhook {
		return ""
	}
	slugs, err := s.List()
	if err != nil {
		return ""
	}
	sec := secrets.Store(secrets.FromEnv(nil))
	if s.secrets != nil {
		if got, err := s.secrets(); err == nil {
			sec = got
		}
	}
	for _, slug := range slugs {
		name := slug + ".yaml"
		if name == file {
			continue
		}
		src, err := os.ReadFile(filepath.Join(s.dir, name))
		if err != nil {
			continue
		}
		other, errs := workflow.Parse(name, src, sec)
		if len(errs) > 0 || other.Trigger.Kind != workflow.Webhook || other.Trigger.Path != wf.Trigger.Path {
			continue
		}
		return fmt.Sprintf("%s: on.webhook.path: %s is already used by %s", file, wf.Trigger.Path, name)
	}
	return ""
}
