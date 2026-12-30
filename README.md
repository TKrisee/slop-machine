<img src="web/src/logo.svg" width="96" alt="">

# Slop Machine

Slop Machine is a local app for macOS, Linux and Windows. You say in a chat what you want built. Codex and Claude agents plan the work, build it in your project folders, check it, and commit it to your local Git. One program serves the app in your browser. It listens only on your own computer, unless you add [more of your computers](docs/computers.md).

**[Download it for Mac, Windows or Linux](https://tkrisee.github.io/slop-machine/)**, or let Codex or Claude Code set it up: `Set up Slop Machine from https://github.com/TKrisee/slop-machine and follow its SETUP.md.`

You need Git, the Codex CLI, and an account for Codex or Claude. For Claude agents you also need Claude Code. With Claude alone, Codex only lends its sandbox and nobody has to sign in to it. [Install and start](docs/install.md) has the versions and what each system needs.

## What it does

- **You say yes first.** Every project starts with a card that says what the lead understood, what you'll get and what it assumes. [Starting a project](docs/projects.md#starting-a-project)
- **One chat for everyone.** The lead plans and answers you, and workers build the parts side by side. You read along and can write to any of them, or to several at once. [The project chat](docs/projects.md#the-project-chat)
- **Checked before it counts.** The app runs a check for every part, another agent tries out anything bigger than a small edit, and the lead reviews every milestone. [Checks and proof](docs/delivery.md#checks-and-proof)
- **Your folder stays whole.** Agents work in copies. Your folder gets a milestone when it has passed, and your upstream only if you allow it. [Delivery](docs/delivery.md#delivery)
- **Codex and Claude fill in for each other** when one reaches its usage limit. [Usage and provider switching](docs/settings.md#usage-and-provider-switching)
- **Several computers share the work.** [Several computers](docs/computers.md)
- **Your tools and know-how.** Agents can use your [MCP servers](docs/mcp-servers.md), and ask first if you want. They follow [skills](docs/skills.md) and learn new ones from the work.

## Everything in detail

| Page | What's in it |
| --- | --- |
| [Install and start](docs/install.md) | Requirements, Linux, building it yourself, options, where the data is |
| [Projects and the chat](docs/projects.md) | The Shop, start cards, milestones, workers, commands, images, removing a project |
| [Checks and delivery](docs/delivery.md) | Checks, your uncommitted files, `Finished`, pushing and pull requests, opening the result |
| [Settings](docs/settings.md) | Access levels, missing programs, usage limits, models, updates, storage |
| [Several computers](docs/computers.md) | Adding one, and what runs where |
| [Moving to another computer](docs/settings.md#move-to-another-computer) | Your projects and chats from a backup |
| [MCP servers](docs/mcp-servers.md) | Setting them up, which tools agents may use, a browser for the agents |
| [Skills](docs/skills.md) | Adding your own, and what agents learn |
| [Safety](docs/safety.md) | What agents can and can't touch, and where passwords are kept |

[ARCHITECTURE.md](ARCHITECTURE.md) is for changing the code, and [contract/api.md](contract/api.md) describes the HTTP API.

## Build it yourself

With Go 1.26 or newer, a C compiler, Node.js and npm:

```sh
npm --prefix web ci
make build
./bin/slop-machine
```

[Build and start](docs/install.md#build-and-start) explains the packages for each system and the options.

## License

Slop Machine is open source under the [MIT License](LICENSE). The libraries in it have their own, in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md), and so do the skills that came from somewhere else, in their folders under `seed/skills`.
