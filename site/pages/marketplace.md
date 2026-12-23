# Marketplace skill

This repository is a plugin marketplace for Claude Code and Codex. It holds one plugin, named `ralphex`, with two skills. The skills teach the agent what ralphex does and guide you through install, upgrade and configuration.

| Skill | What it does |
|-------|--------------|
| `ralphex` | Explains the modes, the plan format and the options. Checks the install, the version and the configuration. Then it goes on with your request. |
| `ralphex-setup` | Asks what you want: learn, install or upgrade, or configure this repository. Then it guides you through that path. |

In Claude Code, call the skills with `/ralphex` and `/ralphex-setup`. In Codex, call them with `$ralphex` and `$ralphex-setup`. The namespaced form `/ralphex:ralphex-setup` also works in Claude Code when two skills have the same name.

## Add the marketplace in Claude Code

```
/plugin marketplace add svtlv/ralphex
/plugin install ralphex@ralphex
```

To update the plugin later, run `/plugin marketplace update ralphex`. Then update the plugin from the `/plugin` menu.

## Add the marketplace in Codex

```
codex plugin marketplace add svtlv/ralphex
codex plugin add ralphex@ralphex
```

The two commands are the ones that `codex plugin marketplace add --help` and `codex plugin add --help` print. To update the plugin later, run `codex plugin marketplace upgrade ralphex`.

## What the program is called

This fork installs the program as `ralphex.windows` with Homebrew and `go install`. The script `scripts/install.sh` installs it as `ralphex`. The skills look for `ralphex.windows` first, then for `ralphex`, and use the name they find in every command.

## Install check

The skill `ralphex` checks the install first. When ralphex is not installed, `/ralphex` starts the skill `ralphex-setup` by itself on its install path. In Claude Code it uses the Skill tool. In Codex it follows `$ralphex-setup` in the same turn. The install command still needs a yes from you. After the setup is complete, the skill continues with your original request.

When ralphex is installed and configured, and you do not ask to reconfigure, `/ralphex` does not start the skill `ralphex-setup` and asks no setup question.

## Configuration check

ralphex counts as configured when `.ralphex/config` in the repository, or the global config file, has at least one active setting. The global config file is `~/.config/ralphex/config`, or `config` in the folder of `RALPHEX_CONFIG_DIR` when that variable is set. An active setting is a line that is not empty and does not start with `#` or `;`. A file with only comments does not count, because ralphex installs its config as a commented template.

There are three rules:

1. Configured: `/ralphex` does not start setup and goes to your request.
2. Configured, and you ask to reconfigure: `/ralphex` starts the configure path of `ralphex-setup`. It first shows the current active settings and asks one question: keep it, or change it. Keep it changes no file.
3. Not configured: `/ralphex` asks one question, configure now or continue with the built-in defaults. On yes it starts the configure path and then continues with your original request. On no it continues at once and does not ask again in this conversation.

## Upgrade check

When ralphex is installed, `/ralphex` compares the installed version with the newest release of [svtlv/ralphex releases](https://github.com/svtlv/ralphex/releases). Release tags have the form `vX.Y.Z-windows.N`. The skill compares N as a number, so `windows.10` is newer than `windows.9`. Tags without the `-windows.N` suffix are upstream tags and the skill ignores them.

When a newer release exists, the skill shows both versions and asks once: upgrade now, or continue. On yes it starts the upgrade path of `ralphex-setup` and then continues with your original request. On no it continues and does not ask again in this conversation.

- The check runs at most once in a conversation.
- It is best effort and uses a short timeout.
- With no network, or with a version that cannot be compared (a development build, or no `-windows.N` suffix), it says nothing and continues.
- It never upgrades without a yes.
- It does not offer the upgrade while a ralphex run is active.

## When the setup skill starts

`/ralphex` starts `ralphex-setup` only in these cases:

1. ralphex is not installed.
2. A tool that your request needs is missing, for example no usable agent CLI (`claude`, or `codex` when the codex executor is configured).
3. You ask to install, upgrade, configure or reconfigure.
4. The upgrade check finds a newer release and you answer yes.
5. ralphex is not configured and you answer yes to the configuration question.

"Not configured" does not block your request. A no answer goes on with the built-in defaults.

```
/ralphex
   |
   v
install check --- not installed ---> ralphex-setup (install path, asks yes)
   |                                          |
   v                                          |
upgrade check --- newer + yes ------> ralphex-setup (upgrade path)
   |                                          |
   v                                          |
configuration check - not set + yes -> ralphex-setup (configure path)
   |                                          |
   v                                          |
your request <--------- setup complete -------+
```

**Note:** The flow shows the three checks that `/ralphex` runs before your request. Only a missing install, a yes to an upgrade or a yes to configuration sends you to `ralphex-setup`. After the setup, the original request goes on.

## The setup skill

`ralphex-setup` asks what you want: learn, install or upgrade, or configure this repository. The configure path detects the git root, the current and default branch, the existing config files, the language and the test and lint commands. It proposes defaults, shows the diff before it writes a file, and never puts a secret in the repository. For Docker and AWS Bedrock, read the [Bedrock setup guide](https://github.com/svtlv/ralphex/blob/windows/docs/bedrock-setup.md) and the Docker wrapper script [ralphex-dk.sh](https://github.com/svtlv/ralphex/blob/windows/scripts/ralphex-dk.sh).
