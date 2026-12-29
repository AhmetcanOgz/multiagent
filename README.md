**English** | [Türkçe](README.tr.md)

# multiagent

A Go tool that runs terminal coding agents in parallel under a single orchestrator.
A planner splits the task into subtasks, the subtasks run on Claude Code, Codex CLI and Antigravity CLI
in dependency order, and a single report comes out at the end.

```
task → planner → subtasks (DAG) → agents (parallel) → verification → report
```

## Features

- **Planning:** the planner splits the task into subtasks with `depends_on`. Independent ones run in parallel;
  dependent ones get the output of the earlier ones in their prompt.
- **Multiple accounts:** rate limits are tracked per account. When an account hits its limit, the work moves to
  another account or provider without using up an attempt.
- **Circuit breaker and budget:** an account that hits a limit or keeps failing is put on cooldown. You can cap
  total cost and tokens.
- **Verification step:** after each subtask the harness runs your command (e.g. `go test ./...`). If it fails,
  the output goes back to the same agent in the same session.
- **Command permissions in one place:** allowed shell commands are defined once in the config and translated to
  each CLI's own permission mechanism.
- **TUI and headless mode:** a terminal interface for live monitoring, and a `run` command for scripts.

## Requirements

- Go 1.24.7 or later
- The CLIs you want to use, installed and signed in:

| Provider | Binary | Sign-in |
|---|---|---|
| `claude` | `claude` | run `claude` and sign in |
| `codex` | `codex` | `codex login` |
| `antigravity` | `agy` | run `agy` and sign in |

You don't need all of them; set `enabled: false` in the config for the ones you don't use.

## Installation

```sh
git clone https://github.com/AhmetcanOgz/multiagent.git
cd multiagent
go build -o multiagent ./cmd/multiagent
./multiagent init     # writes a sample multiagent.yaml
./multiagent check    # validates the config and the CLIs
```

To install without cloning:

```sh
go install github.com/AhmetcanOgz/multiagent/cmd/multiagent@latest
```

## Usage

```sh
./multiagent                       # TUI
./multiagent run "task"            # headless: log to stderr, report to stdout
./multiagent run -v "task"         # also log tool calls and commands
./multiagent -config other.yaml    # use another config file
```

### Live office

With `-web`, the harness shows what the agents are doing right now as a small pixel-art office in the browser:

```sh
./multiagent -web                  # alongside the TUI, http://127.0.0.1:7777
./multiagent -web run "task"       # works in headless mode too
```

Each worker sits at a desk, and a speech bubble shows whether it is reading, writing, running a command, waiting
for verification or on a rate-limit break. The planner pins the tasks to a whiteboard as sticky notes. The page is
read-only; tasks are still given from the terminal. Change the address with `-web-addr`.
To see it without running any agents, open `http://127.0.0.1:7777/?demo`.

TUI keys: `enter` submits a task, `tab` switches between Log and Report, `ctrl+n` / `ctrl+p` select a task,
`ctrl+x` cancels the selected task, `ctrl+c` quits.

Prefix a task to control planning:

- `plan: ...` runs the planner even if the task is short.
- `single: ...` gives the task to a single agent without splitting it.

Without a prefix, single-line tasks that are shorter than `planner.min_words` words and contain no numbered items
skip the planner.

## Configuration

Settings are read from `multiagent.yaml` in the working directory. All fields are optional; the full annotated
template is in [cmd/multiagent/example.yaml](cmd/multiagent/example.yaml).

```yaml
workdir: ~/projects/my-repo         # where the agents work
verify: go test ./...               # verification run after each subtask

commands:                           # allowed shell command prefixes
  allow: [ls, cat, grep, go, gofmt, git status, git diff]
  deny: [sudo]

planner:
  provider: claude                  # none: the task is not split

providers:
  claude:
    agents: 2
    extra_args: [--permission-mode, acceptEdits]
  codex:
    agents: 1
    extra_args: [--sandbox, workspace-write]
  antigravity:
    agents: 1
    extra_args: [--mode, accept-edits]
```

### Command permissions

The `commands` list matches prefixes word by word: the rule `go` allows `go test ./...` but not `gofmt`.
It is applied differently for each provider:

| Provider | How it is applied |
|---|---|
| `claude` | Passed as `--allowedTools` and `--disallowedTools` flags |
| `antigravity` | Synced into `~/.gemini/antigravity-cli/settings.json` at startup |
| `codex` | Not affected; limited by its sandbox (no writes outside the working directory, no network) |

Antigravity's settings file is shared by all your projects. Without a `commands` section the harness leaves it
alone; an explicitly empty list (`allow: []`) removes the rules it added earlier.

The Claude and Antigravity agents are also told about the list in their prompt.

The allow list is not a sandbox. If commands such as `python`, `go run` or `dotnet test` are allowed, the code the
agent runs through them is not restricted by the list. Don't keep credentials for a real database in the directory
the agents work in.

### Multiple accounts

For Claude and Codex, each account signs in from its own directory, set with `home:`:

```yaml
providers:
  claude:
    accounts:
      - name: personal
        home: ~/.claude-personal    # first-time setup: CLAUDE_CONFIG_DIR=~/.claude-personal claude
      - name: work
        home: ~/.claude-work
```

Antigravity works with a single account. Check each provider's terms before using more than one account.

## Architecture

| Package | Role |
|---|---|
| `internal/cli` | Runs each CLI once per task in headless JSON mode and maps its events to a common model |
| `internal/pool` | Manages lanes (provider and account) and worker slots |
| `internal/limits` | Per-account circuit breaker and global budget |
| `internal/orchestrator` | Planning, DAG scheduling, failover, verification, report |
| `internal/config` | YAML loading, defaults, validation |
| `internal/tui` | Terminal interface |
| `internal/web` | Live office view in the browser |
| `internal/testutil/fakecli` | Fake CLI for tests that speaks all three CLIs' formats |

The CLIs expect a TTY in interactive mode, so they are not driven as long-lived processes. Each turn is a separate
process; the conversation continues through the session ID and resume.

## Development

```sh
go test -race ./...
```

The tests use a fake CLI, so no real accounts are needed.

## Known limitations

- Antigravity cannot ask for approval in headless mode: a command that is not on the allow list ends the turn. The
  harness goes back to the same session and asks the agent to try another way, but this uses up an attempt.
- Antigravity uses noticeably more tokens than Claude for tasks of the same size.
- The Codex sandbox has no network access, so new packages cannot be downloaded. If you need that, add
  `-c sandbox_workspace_write.network_access=true` to `extra_args`.
- Claude reports an API-equivalent cost even on a subscription; that amount is not billed.

## License

[MIT](LICENSE)
