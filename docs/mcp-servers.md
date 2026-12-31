# MCP servers

Paste a standard `mcpServers` JSON object in **Settings** > **MCP servers**. Each server needs its own name of 1–64 letters, digits, dashes or underscores.

- A command-line server has `command`, `args` and `env`. In place of a program's name, `command` can be a package from npm or PyPI, such as `npm:@playwright/mcp@0.0.88`. The app then [gets the package itself](#servers-the-app-gets-itself). It can also be [a repository on GitHub, GitLab or Forgejo](#your-own-server-from-a-repository), such as `github:you/your-server`. Put its secrets in `env`. On the main computer the server also gets the app's own environment. `command` and `args` can use only `$HOME`, `$PATH`, `$TMPDIR`, `$LANG` and `$LC_ALL` from it (also as `${HOME}`). Any other variable, or an unset one, stops the server from starting, so no secret shows in the process list. `env` values are used exactly as written.
- A web server has an `http` or `https` `url` and optional `headers`. Put its secrets in `headers`.
- When you edit a server, a secret you leave out keeps its value. Changing its command, arguments or URL needs every secret again, switches the server off in every project and forgets what you decided about its tools.
- For a web server without headers, **Check sign-in** finds out how it signs in. When it uses OAuth, **Sign in** appears. This needs a server that supports discovery and client registration.
- GitHub's server (`https://api.githubcopilot.com/mcp/`) signs in through the Slop Machine MCP GitHub App: press **Sign in** and enter the code on GitHub. **Choose repos** installs the app on your account or organization. Agents' GitHub tools are read-only.
- When a sign-in runs out, the Shop shows "MCP sign-in required".

A new server is off in every project. Switch it on in the project's settings, for the lead, the workers or both. On the main computer, a command-line server runs with your normal permissions and can write outside the project, unless the app [gets it itself](#servers-the-app-gets-itself). A web server's tools can change data in that service. The project's chat then tells the lead, which gives you a new start card or changes the plan when the server matters for the work. When your request names a tool or service the lead can't use yet, the lead looks on the web for how agents can use it. A card in the chat then tells you step by step what to set up, or you go on without it. For an MCP server you don't have to report back. Once it is in the list, and signed in where it needs that, the card has an **Allow** button that switches it on in the project, for the lead and the workers. A server that was only switched off needs nothing but that press. The lead hears it and goes on. When a worker finds out during its work that it needs a server that is off, a card asks you too, and the worker goes on where it stopped. The lead also hears it when a server can't be used any more, because you switched it off or removed it, or its sign-in ran out, and asks again if the work needs it.

When a server says how its tools are meant to be used (`instructions` in MCP), an agent gets to read that when it first calls one of them.

## Servers the app gets itself

Many MCP servers are packages on npm or PyPI, and most of those need no key. You don't have to set these up. When the lead or a worker finds that the work needs one, a card asks you, such as "This project needs a browser for the agents. Allow the app to add the MCP server playwright?", and names the package. After **Allow** the app gets it, starts it wherever an agent works with it, and lists it in **Settings** > **MCP servers**, where you can remove it. It starts at **Ask first**.

When the server needs a key, the card says where you get one and has a field for it. **Allow** works once the key is in there. The app keeps the key with those of your other servers. It never shows it in the chat, and only that server gets it. You can enter another one later in **Settings** > **MCP servers**.

Such a server can read files and use the internet, but it can write only in the copy of the project it is used for and in the few places that [agents' commands](safety.md#commands-outside-the-sandbox) can. For the lead it runs in a folder of its own. It gets the `PATH` but nothing else from your environment, and a home folder of its own unless the access level is High or Full. At the access level Full it can write everywhere, like everything agents start. When you change the level, a server that is running keeps what it could do until that agent's session ends.

When Node.js or uv is missing, which run these packages, the app installs it in its own folder, as it does with other [missing programs](settings.md#missing-programs).

## Your own server from a repository

A server that you make yourself can come from your repository's releases, on every computer and system. These places are supported:

| Where the repository is | `command` |
|---|---|
| GitHub | `github:owner/repository` |
| GitLab | `gitlab:owner/repository`, with all groups: `gitlab:group/subgroup/repository`. If the first of several groups has a dot in its name, write `gitlab.com/` before it, or it counts as an address. |
| Codeberg, which runs Forgejo | `forgejo:owner/repository` |
| A GitLab or Forgejo server of your own | its address before the owner: `gitlab:git.example.com/owner/repository`, `forgejo:git.example.com/owner/repository`. It needs `https`. |

The app uses the newest release. When an agent starts the server, the app looks for a newer one, at most every ten minutes. With a tag, as in `github:owner/repository@v1.2.0`, it stays at that one, and looks in the same way whether its files were replaced: every ten minutes on GitHub when you are signed in there, and otherwise once a day. The limits are those of the servers above.

- Give the release one file for each system, a `.zip` or for Linux a `.tar.gz`, with the system in its name: `your-server-macos-arm64.zip`, `your-server-windows-x64.zip`, `your-server-linux-x64.tar.gz`. A draft or a pre-release doesn't count.
- In the file, at the top or in its only folder, is a program that starts the server. It is called like the repository, with `.exe` or `.cmd` at the end on Windows. What it needs is in the file too.
- For a private repository on GitHub, or one without a tag, sign in to GitHub's server in **Settings** > **MCP servers**. Choose a private one under **Choose repos**.
- For a private repository on GitLab or Forgejo, make an access key there that can only read it: `read_api` on GitLab, read access to repositories on Forgejo. Add it to the server's `env` as `REPOSITORY_KEY`. The app sends it only to the address of that GitLab or Forgejo. The server itself doesn't get it.
- The main computer downloads the file for the others, so your sign-in and your key stay there. When GitLab or Forgejo doesn't say a file's checksum (SHA-256), the main computer downloads the file once more to work it out. Every computer checks its file against that.

## On your other computers

With [several computers](computers.md#several-computers), you set a server up once, on the main one. What you chose for it in a project counts everywhere, and the cards are in the project's chat as always.

- The main computer makes the calls to a **web server** for all agents. Its address, keys and sign-in stay there.
- A **command-line server** starts on the computer where the agent works, so it can use the programs there. The other computer gets the command and the keys for it from the main one each time it starts, and doesn't save them. There it has the limits described above, by that computer's access level, also when you pasted it yourself. A program that its command needs is installed if the app [can do that](settings.md#missing-programs).

A command with a path that exists only on the main computer can't start on another one, and neither can a server for another system. A server of your own can [come from a repository](#your-own-server-from-a-repository) instead of a path. A task that needs such a server then goes to a computer where it does start. **Settings** > **Computers** says which servers don't start on a computer. The app tries again after an hour, or when that computer connects again or gets another access level.

When you set a command-line server up under the same name on the other computer's own page, the agents there use that one instead.

## Which tools agents may use

For the lead and for the workers of a project, each server is at one of these:

- **Off**: they can't use it.
- **Ask first**: a card asks you when an agent wants to use a tool you haven't decided about. A server that you allow on a card, such as "This project needs your connection to X. Allow it?", starts here.
- **Everything**: they use all its tools without asking. A server that you had switched on in an older version is here.

The card is in the project's chat and in the **Inbox**. It says which agent wants to use which tool of which server, what the tool does in the server's own words, and what the agent wants to send. For a server that you allowed on a card, it also names the package or repository. Passwords and the server's stored secrets are hidden. Only that agent waits, the others go on. A pressed button isn't a message in the chat:

- **Allow once** and **Deny** count for this one call. After **Deny** the agent goes on without it, or says what is missing.
- **Always allow** and **Never allow** count for this tool from now on, for the lead or for all workers of this project. The Reviewer and the Tester count as workers. Agents no longer see a tool that is never allowed, and that also holds with **Everything**.

You can also decide beforehand: in the project's settings, press a server's name to see all its tools. The app starts the server for that. For each tool, choose for the lead and for the workers:

- **Default**: what you chose for the server counts.
- **Always allow** or **Never allow**: the same as on a card. What you decided on one is here too, and **Default** takes it back.

**Pause**, **Stop** and a restart of Slop Machine close such a card. When the tool is still needed after that, a new one asks. In a paused project only the lead can ask, because it still answers you there.

## Changes while agents work

Switching a server off, changing it or removing it also reaches the agents that are working, on other computers too: their next call to it is refused, and they go on without it. A call that is already running finishes. A server that was off when an agent started reaches it only in its next session.

An agent waits 15 seconds for its servers when it starts, and then begins with the tools that are there. A command-line server gets up to five minutes, because it may have to be downloaded first, and the agent gets its tools as soon as they are there. A task that can't do without such a server begins only then.

Slop Machine is the only MCP server agents talk to. It calls your servers for them and keeps the secrets and sign-ins itself, in your system's credential store (the macOS Keychain, the Linux Secret Service or the Windows Credential Manager). A tool whose description or answer contains a stored secret is withheld. A Linux computer that has none, as most without a desktop, keeps them in the file `secrets.json` in the app's data folder. When the app can't read the store, the servers show as locked.

On macOS only Slop Machine itself can read what it saved. When any other program tries, an agent's command too, macOS asks you for your password first. If it asks whether another program, such as `security`, may use "Slop Machine" from your keychain, choose **Deny**. If you built Slop Machine yourself without signing it, macOS takes each new build for another program and asks about `slop-machine`; then choose **Always Allow**. At the access level Full nothing stops a command from changing your other programs and settings, so there it could still find a way around this.

## A browser for the agents

With Playwright's server, the workers and the Tester can open a project's pages in a browser, click and look at them. It needs Node.js 20 or newer and Chrome. When the work needs a browser, the lead can ask you for it, and one press on the card is enough. You can also paste this in **Settings** > **MCP servers**, and switch the server on for the workers in the project's settings:

```json
{
  "mcpServers": {
    "playwright": {
      "command": "npx",
      "args": ["-y", "@playwright/mcp@0.0.88", "--headless", "--isolated"]
    }
  }
}
```

When one of your other computers is a Mac, add `"--no-sandbox"` to `args`: macOS doesn't let Chrome set up its own protection inside the app's.

A project you have just imported has no server on yet, so its Tester works without a browser and says that it couldn't look at the pages.
