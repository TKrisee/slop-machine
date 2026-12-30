# Install and start

## Requirements

- Git 2.40 or newer. Every project is a local Git repository. A remote is optional, and any host works: GitHub, GitLab, Bitbucket or another. Slop Machine runs Git with your own Git setup: your name and email, your hooks, your SSH agent and your credential helpers. Without a name or an email address in Git, its commits get your account's name, or "Slop Machine", and `slop-machine@localhost`.
- [Git LFS](https://git-lfs.com), if a repository keeps large files with it. Run `git lfs install` once, as you would to work by hand.
- Codex CLI 0.177.1 or newer on the `PATH` the app starts with. The app uses Codex's sandbox for checks, so it is needed even if Claude does all the work. Sign in to it only if you want Codex agents.
- Claude Code 2.1.353 or newer, if you want Claude agents. On Windows, the one from npm doesn't work: it can't take an agent's long instructions.
- On Linux, `bubblewrap` and `socat` from your package manager, which the CLIs' sandboxes use. Ubuntu 24.04 also needs a [permission for them](#on-linux).
- Programs your projects need, such as Node.js or Godot, can be missing: Slop Machine installs many of them itself, once you allow it (see [Missing programs](settings.md#missing-programs)). Others, such as Unity, you install yourself.

Both CLIs have an installer of their own that needs neither npm nor an administrator:

| | Mac and Linux | Windows, in PowerShell |
| --- | --- | --- |
| Codex | `curl -fsSL https://chatgpt.com/codex/install.sh \| sh` | `irm https://chatgpt.com/codex/install.ps1 \| iex` |
| Claude Code | `curl -fsSL https://claude.ai/install.sh \| bash` | `irm https://claude.ai/install.ps1 \| iex` |

Many Linux systems come without npm. If you do use it and it stops with `EACCES`, it may not write to the system's folder. Use these installers instead.

Sign in through each provider's own CLI, with `codex login` or `claude auth login`. One of the two is enough. With a subscription the agents use that, also when `ANTHROPIC_API_KEY` is set. If there is only a key, **Settings** > **Providers & limits** says that each use costs money. When a CLI is missing, too old or signed out, the chat and **Settings** > **Providers & limits** say what to type, and the app sees within a minute that it is done. It looks only in the `PATH` that it was opened with, so after an installation it can need a restart.

## Build and start

To build Slop Machine you also need Go 1.26 or newer with cgo, a C compiler (on macOS, the command-line build tools), Node.js and npm.

```sh
npm --prefix web ci
make build
./bin/slop-machine
```

The app opens in your browser with a one-time sign-in link. A new installation first asks whether this is your main computer, works along with [another one](computers.md#several-computers), or [goes on from a backup](settings.md#move-to-another-computer). Starting it a second time makes the copy that is already running open your browser with a new link. When you start another version, or the same one from another folder, the running one stops and the one you opened takes over. **Settings** > **App & storage** > **Stop Slop Machine** ends it, and so does the app's icon on a Mac and on Windows.

On a Mac, `make app` then packs that build as `bin/Slop Machine.app`. Move it to your Applications folder and open it like any other app. It runs in the background, without a window or an icon in the Dock. Its icon in the menu bar shows that it is running, and its menu has **Open Slop Machine** and **Stop Slop Machine**. When you sign out or shut down, the app stops the same way. It writes what it has to say to `~/Library/Logs/Slop Machine.log`. `make app SIGN="Developer ID Application: …"` signs it with your own certificate.

On Linux, `make tarball` packs that build as `bin/slop-machine-<version>-linux-<amd64 or arm64>.tar.gz` (see [On Linux](#on-linux)).

On Windows, `make app` builds `bin/Slop Machine.exe`, one file that you can put anywhere and open with a double-click, and packs it as `bin/slop-machine-<version>-windows-amd64.zip`. Run it in Git Bash, with `gcc` and `make` from MinGW-w64 on the `PATH`. The app runs in the background, without a window. Its icon beside the clock shows that it is running: a click opens it in the browser, and a right-click offers **Stop Slop Machine** too. When you sign out or shut down, the app stops the same way. Windows puts new icons behind the small arrow there, from where you can drag them out. The app writes what it has to say to `%LOCALAPPDATA%\Slop Machine.log`, unless you send its output somewhere else. The program isn't signed, so Windows warns when you first open one you downloaded: choose **More info**, then **Run anyway**. Quit the app before you put a new version in its place.

`make build` takes its version from the exact Git tag when it matches `vMAJOR.MINOR.PATCH`. To set one, run `make build VERSION=v1.0.0`. Other builds show "development build" under **Settings** > **About**. `make test` runs all tests.

Options:

- `--no-browser` prints a one-time link instead of opening a browser, also when Slop Machine is already running.
- `--enable-agent-runs=false` opens the chat without starting agents.
- `--data-dir /absolute/path` keeps a separate profile. On macOS, `open -n -a "Slop Machine" --args --data-dir /absolute/path` starts it beside a running one.
- `--computers-at 127.0.0.1:47811` is for trying out [several computers](computers.md#several-computers) with two profiles on one: the main one then answers only there, and only to copies of the app on the same computer. The default is port 47810 in your local network.

- `--debug` writes the [debug logs](settings.md#updates-start-on-login-keep-awake-and-storage) in this run, from its first moment on, whatever the settings say. On macOS: `open -a "Slop Machine" --args --debug`. An app that is already running has to be quit first.

`make build-service` builds a development binary without the browser app. Agents stay off in it unless you add `--enable-agent-runs`.

Slop Machine keeps its data in a `SlopMachine` folder in your user settings folder (`~/Library/Application Support/SlopMachine` on macOS, `~/.config/SlopMachine` on Linux, `%APPDATA%\SlopMachine` on Windows), or in the `--data-dir` folder. Slop Machine reads only data this version wrote: it stops on a database from any other version and names the file, so move that folder aside and start again. While a part is being built, Claude Code also keeps its worker's session in its own folder (`~/.claude`), so that after you close and reopen the app the worker goes on where it was. The app deletes it with the worker's copy.

### On Linux

Unpack the download where you want to keep it, and run `open` in its `slop-machine` folder: right-click it and choose **Run as a Program**, or type `./open` in a terminal. From then on Slop Machine is in your applications menu. It runs in the background and writes what it has to say to `~/.local/state/slop-machine.log`. When the desktop has started it at login, most systems have that in their journal instead: `journalctl --user | grep slop-machine`. **Update now** in the app replaces the program in this folder. You can also unpack a new version yourself and run its `open`: the menu then leads there, and you can delete the old folder.

The download needs glibc 2.34 or newer, which Ubuntu 22.04, Debian 12, Fedora 35 and later ones have. The Git that comes with Ubuntu 22.04 and Debian 12 is too old, so install a newer one there.

The CLIs' sandboxes need two packages:

- On Ubuntu, Debian, Pop!_OS and systems like them: `sudo apt install bubblewrap socat`
- On Arch Linux, Omarchy and systems like them: `sudo pacman -S --needed bubblewrap socat`

**Settings** > **Providers & limits** says when one is missing.

Ubuntu 24.04 also refuses the sandboxes until you allow them, once, in a terminal. Without that every check in the sandbox fails with "setting up uid map: Permission denied".

```sh
sudo apt install bubblewrap socat apparmor-profiles
sudo install -m 0644 /usr/share/apparmor/extra-profiles/bwrap-userns-restrict /etc/apparmor.d/
sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns-restrict
```

### Without a desktop

On a Linux computer without a desktop, such as a small Raspberry Pi or a server that you use through SSH, `./open` prints a link instead of opening a browser. The page answers only on that computer itself, so `./open` also prints an `ssh` command that brings it to the computer you sit at. Run that one there, with the address and what else you use to sign in, such as `-i`, and leave it open. Then open the link in your browser. It works once, for two minutes, and `./open` gives you a new one at any time. If the command says that port 47801 is already in use, put another number for it, there and in the link.

On the page you choose whether this is your main computer or [works along with another one](computers.md#several-computers), and find this computer's own settings.

**Start on login** starts the app with the computer there, without anybody signing in, as a service of your account (`systemctl --user`). For that, the app has the system keep your account's services running while you are signed out. If the setting says that your system refuses this, `sudo loginctl enable-linger $USER` allows it; then switch the setting off and on again. When you switch the setting off, the service goes, and that permission stays, because without it a running app could end when you sign out. `loginctl disable-linger` takes it back.
