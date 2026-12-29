# MCP servers

Paste a standard `mcpServers` JSON object in **Settings** > **MCP servers**. Each server needs its own name of 1–64 letters, digits, dashes or underscores.

- A command-line server has `command`, `args` and `env`. Put its secrets in `env`. The server also gets the app's own environment. `command` and `args` can use only `$HOME`, `$PATH`, `$TMPDIR`, `$LANG` and `$LC_ALL` from it (also as `${HOME}`). Any other variable, or an unset one, stops the server from starting, so no secret shows in the process list. `env` values are used exactly as written.
- A web server has an `http` or `https` `url` and optional `headers`. Put its secrets in `headers`.
- When you edit a server, a secret you leave out keeps its value. Changing its command, arguments or URL needs every secret again, switches the server off in every project and forgets what you decided about its tools.
- For a web server without headers, **Check sign-in** finds out how it signs in. When it uses OAuth, **Sign in** appears. This needs a server that supports discovery and client registration.
- GitHub's server (`https://api.githubcopilot.com/mcp/`) signs in through the Slop Machine MCP GitHub App: press **Sign in** and enter the code on GitHub. **Choose repos** installs the app on your account or organization. Agents' GitHub tools are read-only.
- When a sign-in runs out, the Shop shows "MCP sign-in required".

A new server is off in every project. Switch it on in the project's settings, for the lead, the workers or both. A command-line server runs with your normal permissions and can write outside the project. A web server's tools can change data in that service. The project's chat then tells the lead, which gives you a new start card or changes the plan when the server matters for the work. When your request names a tool or service the lead can't use yet, the lead looks on the web for how agents can use it. A card in the chat then tells you step by step what to set up, or you go on without it. For an MCP server you don't have to report back. Once it is in the list, and signed in where it needs that, the card has an **Allow** button that switches it on in the project, for the lead and the workers. A server that was only switched off needs nothing but that press. The lead hears it and goes on. When a worker finds out during its work that it needs a server that is off, a card asks you too, and the worker goes on where it stopped. The lead also hears it when a server can't be used any more, because you switched it off or removed it, or its sign-in ran out, and asks again if the work needs it.

## Which tools agents may use

For the lead and for the workers of a project, each server is at one of these:

- **Off**: they can't use it.
- **Ask first**: a card asks you when an agent wants to use a tool you haven't decided about. A server that you allow on a card, such as "This project needs your connection to X. Allow it?", starts here.
- **Everything**: they use all its tools without asking. A server that you had switched on in an older version is here.

The card is in the project's chat and in the **Inbox**. It says which agent wants to use which tool and what it wants to send. Passwords and the server's stored secrets are hidden. Only that agent waits, the others go on. A pressed button isn't a message in the chat:

- **Allow once** and **Deny** count for this one call. After **Deny** the agent goes on without it, or says what is missing.
- **Always allow** and **Never allow** count for this tool from now on, for the lead or for all workers of this project. The Reviewer and the Tester count as workers. Agents no longer see a tool that is never allowed, and that also holds with **Everything**.

You can also decide beforehand: in the project's settings, press a server's name to see all its tools. The app starts the server for that. For each tool, choose for the lead and for the workers:

- **Default**: what you chose for the server counts.
- **Always allow** or **Never allow**: the same as on a card. What you decided on one is here too, and **Default** takes it back.

**Pause**, **Stop** and a restart of Slop Machine close such a card. When the tool is still needed after that, a new one asks. In a paused project only the lead can ask, because it still answers you there.

## Changes while agents work

Switching a server off, changing it or removing it also reaches the agents that are working, on other computers too: their next call to it is refused, and they go on without it. A call that is already running finishes. A server that was off when an agent started reaches it only in its next session.

A server that doesn't answer within 15 seconds when an agent starts is left out for that agent, which works on with its other tools.

Slop Machine is the only MCP server agents talk to. It calls your servers for them and keeps the secrets and sign-ins itself, in your system's credential store (the macOS Keychain, the Linux Secret Service or the Windows Credential Manager). A tool whose description or answer contains a stored secret is withheld. A Linux computer that has none, as most without a desktop, keeps them in the file `secrets.json` in the app's data folder. When the app can't read the store, the servers show as locked.

On macOS only Slop Machine itself can read what it saved. When any other program tries, an agent's command too, macOS asks you for your password first. If it asks whether another program, such as `security`, may use "Slop Machine" from your keychain, choose **Deny**. If you built Slop Machine yourself without signing it, macOS takes each new build for another program and asks about `slop-machine`; then choose **Always Allow**. At the access level Full nothing stops a command from changing your other programs and settings, so there it could still find a way around this.

## A browser for the agents

With Playwright's server, the workers and the Tester can open a project's pages in a browser, click and look at them. It needs Node.js 20 or newer and Chrome. Paste this in **Settings** > **MCP servers**, and switch the server on for the workers in the project's settings:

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

A project you have just imported has no server on yet, so its Tester works without a browser and says that it couldn't look at the pages.
