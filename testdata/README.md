# testdata

Fixture workflows for the tests and `scripts/accept.sh`. The file format is
fixed in M1; until then these are small on purpose, and each invalid file is
wrong in exactly one way, named by the file.

## workflows/valid

- `form-to-chat.yaml`: a webhook trigger, one step that fetches a value and a
  second that uses it and a secret. The sketch in `docs/PLAN.md` §5.

## workflows/invalid

Each must be rejected by `onq validate`, naming the file and the problem.

- `unknown-key.yaml`: a step has a key the format does not define (`retries`).
- `no-trigger.yaml`: there is no `on` section.
- `two-triggers.yaml`: `on` names two triggers; a workflow has exactly one.
- `duplicate-step-name.yaml`: two steps are both named `post`.
- `refers-to-later-step.yaml`: a step uses the output of a step that runs after it.
- `bad-yaml.yaml`: the file is not valid YAML.
