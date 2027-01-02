# Safety

- The app's page is only on your own computer, and only your browser session can use it. When you [add a computer](computers.md#several-computers), the main one also answers in your home or office network, only to the computers you added.
- Agents work in their own copies, never in your folder. Only delivery writes there, with plain Git.
- Copies and temporary folders left by a crash are removed at the next start. A copy's unsaved work is saved first on an archive ref in your repository, where it outlives the copy. A copy whose repository Git can't reach, such as one on a drive that isn't plugged in, stays, and the log names it. Your own worktrees and branches are never touched.
- Your uncommitted work is committed, stashed or left alone. It is thrown away only when you press **Throw them away**.
- Every milestone is proved by the worker's own run of its check and reviewed by the lead before delivery.
- The app pushes only finished work, to the branch that yours follows and to its own branches, only forward, and only when you allow it. No remote branch is overwritten or deleted.
- Files that look like passwords or keys (`.env`, `.envrc`, SSH private keys) and private key contents are never committed.
- Agents can't change `.lfsconfig`.
- Agents' GitHub tools are read-only.
- MCP secrets stay in the credential store. Anything that would show one to an agent is withheld.
- MCP servers, a higher access level and pushing stay off per project until you allow them. A server at **Ask first** asks you about each of its tools. A command-line server that you allowed can read files on every computer where it runs, also at the access level Low. Where it can write is limited [for some](mcp-servers.md#servers-the-app-gets-itself). What you set up on the [page of another computer](computers.md#the-page-on-the-other-computer) counts for every project that runs there.
- Below the access level Full, commands outside the sandbox can write only in the copy and their own folders. Your operating system enforces it.
- Checks run in the worker's copy with a private home folder and their own temporary folder.
- A [daily backup](settings.md#daily-backup) goes into a folder you choose, once you have chosen one. It has no password: anyone who can open the folder can read your chats and projects. The sign-ins and keys that the app keeps aren't in it.
- Remove saves an added folder's state on a backup branch before resetting it.

## Commands outside the sandbox

From the access level Medium on, checks and agents' commands run outside the CLIs' sandbox, so tools that need system services, such as Unity, work. Below Full, your operating system still limits where they write. A command, and everything it starts, can create, change, move or delete files only in:

- its own copy of the project;
- its own temporary folder and private home folder;
- the project's package caches;
- on macOS and Linux, your account's cache folder (`~/Library/Caches`, `~/.cache`), where programs keep what they can make or download again. Some, such as test browsers, are run from there;
- on macOS and Linux, the computer's shared `/tmp`. What was already there can be overwritten but not removed or moved. On Linux a command can't remove its own files there either, so a tool that uses a fixed name in `/tmp`, as Unity does, can hang on its second run in the same copy;
- on macOS, three things in your account's own temporary folder: `TemporaryItems`, where apps keep a file while they save it, the files and folders `mktemp` makes, and new folders with a browser's kind of name, such as `com.google.Chrome.a1B2c3`;
- on Linux, the shared memory in `/dev/shm`.

Every other write is refused. That includes the rest of your home folder, also with the access level High: tools can read their licences and sign-ins there, but can't save anything. When a command ends, everything it started ends too, except on macOS and Linux a program that detaches itself on purpose, as a background service does. That one keeps the same limits. If your computer can't enforce this, the command doesn't start.

On Linux, Landlock does this, a part of the kernel from version 6.2 on. Some systems don't have it, such as Raspberry Pi OS. There `bubblewrap` does it, with a few differences:

- a command can also remove and move what was already in `/tmp`;
- a command sees only its own programs, and a background service it starts ends with it;
- `ssh` may refuse to start because of the files in `/etc/ssh/ssh_config.d`. `ssh -F ~/.ssh/config` leaves them out, or `ssh -F none` when you have no such file.

This limits writing only:

- Commands can read every file you can, and use the network.
- On Linux and Windows, commands may be able to read the MCP secrets and sign-ins Slop Machine saved, because the credential stores there usually answer every program you run. A Linux computer without a credential store, as most without a desktop, keeps them in the file `secrets.json` in the app's data folder, unencrypted. Only your account can read that file, but the agents' commands run in your account. On macOS they can't read them.
- A command-line MCP server gets its secrets as environment variables, also on your other computers, where it starts with the ones from the main computer. While it runs, a command can read them there.
- Agents are told never to run Git. A command can't commit or change your repository, and its `git push` to a server fails.
- A command can ask a program that is already running, such as Docker or systemd, to do something for it.
- Slop Machine runs Git in a copy without this limit. Git settings a command left there don't count, but a Git filter of yours that runs a script from the project runs the copy's version of it.
- On Linux, a command can still change the permissions, owner and dates of your files.
- On Linux and Windows, two Unity projects that compile at the same time share one compiler. While a worker runs Unity, another worker's Unity or your own can fail with "access denied". Run it again when the first has finished.
- On Windows, the limits don't cover the Codex agents that still have Codex's own sandboxed shell: those that only read, such as the lead, and the one that makes a picture in a folder of its own. In our test that sandbox let a command delete a file outside the copy. The agents that work in a copy of your project don't have that shell there.
- On Windows, a command can also write in `AppData\LocalLow`, in the `AppDataLow` part of the registry and on FAT and exFAT drives. The agents' commands use the Unix tools that come with Git for Windows, such as `grep` and `sed`. Below Full they get a copy of their own (about 90 MB, in the app's data folder), because the originals don't start for them while a Git Bash window is open.

A start command behind **Open milestone result** has no such limit: it runs in your own folder, as if you typed it. The delivery card shows the command, and the button does when you point at it.

For Unity, set the access level to High on macOS and Linux. The editor then finds the licence that Unity Hub keeps in your home folder. Hub doesn't have to be open while agents work. Open it now and then, because it renews the licence. On Windows, Unity needs Full, and Hub open.

## Credentials

Slop Machine never handles your provider logins: Codex and Claude use their own CLI sign-ins. Git uses your own SSH agent and credential helpers. MCP secrets and sign-ins, including the GitHub sign-in, live in your system's credential store, or in a file on a Linux computer that has none, and are never given to agents. What an agent's command could still find out is under [Commands outside the sandbox](#commands-outside-the-sandbox).
