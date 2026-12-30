# Run a workflow in the desktop app or browser

Try a workflow that reads an order number and puts it in a reply.
You can check the result without sending anything to another app.

In the [desktop app](DESKTOP.md), open **Local workspace**. In a browser,
open your OnQ server. If you started `onq serve` on this computer with
the default settings, open <http://127.0.0.1:8377/>. If you use
[accounts](INSTALL.md#accounts), sign in as an editor or admin.

## Create a paused workflow

1. Choose **Workflows** and **New workflow**.
2. Enter `first-order` in **Name**. This gives the file its name,
   `first-order.yaml`.
3. Replace the sample in **Workflow YAML** with the text below.

```yaml
name: First order
enabled: false
on:
  webhook:
    path: /hooks/first-order
    respond:
      mode: sync
steps:
  - name: reply
    respond:
      json:
        received: ${trigger.body.order}
```

Choose **Check**. Look for "Valid: first-order.yaml has no errors."
If you see an error, check the indentation and choose **Check** again.
Checking leaves the file unsaved. Choose **Create workflow** to save it.

The page now says **First order** and **Paused**. You can run it by hand.
The webhook waits until you choose **Resume** before it accepts requests.

## Preview the reply and run it

1. Under **Run it now**, replace the **Trigger payload (JSON)** with
   `{"body":{"order":42}}`.
2. Choose **Dry run**. Find **reply** under **Dry-run preview**. Check that
   the result includes `42`. A preview runs no steps and adds nothing to
   **Runs**.
3. Choose **Run first-order**. OnQ opens a numbered run. When it finishes,
   look for **OK** beside **reply**. Expand **Output**. The body contains
   `"received": 42`. The result says `"sent": false` because you ran it by
   hand and no caller was waiting for the reply.
4. Open **Runs** to find the run again. To try another order, open the run,
   expand **Edit trigger payload before re-running**, change `42` to `43`
   and choose **Re-run with this payload**. Check the new run's output.

Leave this example paused. To see a real caller receive an answer, follow
[Try a webhook in the default image](INSTALL.md#try-a-webhook-in-the-default-image).

## When a run fails

Open **Runs**, choose the failed run and read the first failed step's
**Input** and **Output**. If the step tried more than once, expand
**Earlier attempts**. A step marked **not reached** never ran.

![The upload step failed after the backup step succeeded](screenshots/run-light.png#only-light)
![The upload step failed after the backup step succeeded](screenshots/run-dark.png#only-dark)

In this example the backup succeeded and the upload failed. Check whether
the destination received the file before trying again.

- **Re-run from upload** keeps the earlier results and starts at the upload.
  If OnQ cannot reuse them, read the reason on the run page.
- **Re-run all steps** makes the backup again too. Check for anything that
  should happen only once before repeating a whole workflow.
- **Cancel run** stops work still in progress. It cannot take back a message
  or file that a step already sent.

To change the workflow, open it under **Workflows**, choose **Edit**, then
**Check** and **Save**. **Pause** stops automatic starts. **Delete** asks
before removing the file. Past runs remain subject to your
[history settings](FORMAT.md#run-history).
