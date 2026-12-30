# Examples

Eleven workflows to copy, from the [`examples` folder](https://github.com/Lipford-Dutch/onq/tree/main/examples) of the repository. Each file's header says what it does, what it needs and how to try it in one command. Recipes that connect OnQ to the other Lipford-Dutch apps are in [The Lipford-Dutch suite](SUITE.md).

## Try a reply without sending a request

The CLI archive contains the program. The workflow files and sample data
come with the source. Run `onq version`, open [Releases](https://github.com/Lipford-Dutch/onq/releases)
and choose **Source code (zip)** for that version. Unpack it and open a
terminal in the folder containing `examples`. Use a local
[data folder](INSTALL.md#first-run). This example uses the `echo` program
on Linux or macOS.

```sh
onq run examples/sync-webhook.yaml --payload examples/payloads/sync-webhook.json
```

Look for `ok` beside **reply** and **audit**. Run the `onq show` command
printed at the end. The reply contains `"challenge":"abc123"`. The audit
says `sent=false` because this was a manual run. Running the file here
leaves your workflows folder unchanged.

## Backup workflows

`examples/backup-workflows.yaml`

```yaml
--8<-- "examples/backup-workflows.yaml"
```

## Disk alert

`examples/disk-alert.yaml`

```yaml
--8<-- "examples/disk-alert.yaml"
```

## For each

`examples/for-each.yaml`

```yaml
--8<-- "examples/for-each.yaml"
```

## Forward webhook

`examples/forward-webhook.yaml`

```yaml
--8<-- "examples/forward-webhook.yaml"
```

## GitHub release watch

`examples/github-release-watch.yaml`

```yaml
--8<-- "examples/github-release-watch.yaml"
```

## Hello webhook

`examples/hello-webhook.yaml`

```yaml
--8<-- "examples/hello-webhook.yaml"
```

## MCP echo

`examples/mcp-echo.yaml`

```yaml
--8<-- "examples/mcp-echo.yaml"
```

## Site uptime

`examples/site-uptime.yaml`

```yaml
--8<-- "examples/site-uptime.yaml"
```

## Support triage

`examples/support-triage.yaml`

```yaml
--8<-- "examples/support-triage.yaml"
```

## Sync webhook

`examples/sync-webhook.yaml`

```yaml
--8<-- "examples/sync-webhook.yaml"
```

## Weather alert

`examples/weather-alert.yaml`

```yaml
--8<-- "examples/weather-alert.yaml"
```

## The MCP server's config

`examples/config/config.yaml`

```yaml
--8<-- "examples/config/config.yaml"
```

## The agents' config

`examples/config/agents.yaml`

```yaml
--8<-- "examples/config/agents.yaml"
```
