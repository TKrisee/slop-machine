# Setting up Slop Machine for somebody

These are instructions for an AI agent, such as Codex or Claude Code, that a user has asked to set up Slop Machine on their computer. By hand it is easier from the [download page](https://tkrisee.github.io/slop-machine/).

The user may not be a programmer. Tell them in plain words what you are about to install, and ask before you install or replace anything. Passwords, administrator prompts and sign-ins are theirs: say what will appear, and wait.

## 1. See what is there

Read **Requirements** in [docs/install.md](docs/install.md), and **On Linux** on a Linux computer. It has the versions this app needs. Skip Git LFS and `gh` unless the user needs them. In WSL, set everything up in Windows itself. Then check:

- The system: a Mac with an Apple chip, Windows on Intel or AMD, or Linux on Intel, AMD or ARM. There is no download for others: say so and stop.
- On Linux, whether there is a desktop: `ls /usr/share/xsessions /usr/share/wayland-sessions`. If neither folder has anything in it, such as on a server or a small Raspberry Pi, read [Linux without a desktop](#linux-without-a-desktop) first. You may be on that computer, or work on it over SSH from another one of the user's.
- `git --version`
- `codex --version`. Codex has to be installed even if Claude does all the work, because the app uses its sandbox. `codex login status` only matters if the user wants Codex agents.
- `claude --version` and `claude auth status`, if the user wants Claude agents.
- At least one of the two has to be signed in. Ask the user which subscriptions they have, and never have them open an account only for this.
- Whether Slop Machine is already here. Look for a running one too: `pgrep -fl slop-machine`, on Windows `Get-Process 'Slop Machine'`. If there is one, this is an update: the user presses **Update now** under **Settings** > **About**, and the app does the rest. A computer that helps another one has no such button and gets that one's version by itself, so do it on the main one. Go on here only for a version before 0.7.0, which has no button either, or when it can't do it, and give all their computers the same version. Then the user first presses **Stop Slop Machine** under **Settings** > **App & storage**, when no agent is at work.

Install what is missing or too old in the way its own documentation says. For a sign-in, `codex login` or `claude auth login`, tell the user how to open a terminal and give them one line at a time to paste.

## 2. Download the newest version

`https://api.github.com/repos/TKrisee/slop-machine/releases/latest` lists the files under `assets`:

| System | The file's name ends with |
| --- | --- |
| Mac | `-macos-arm64.zip` |
| Windows | `-windows-amd64.zip` |
| Linux on Intel or AMD | `-linux-amd64.tar.gz` |
| Linux on ARM | `-linux-arm64.tar.gz` |

Download the one from its `browser_download_url`. Compare its SHA-256 with the `digest` in that list, and stop if they differ.

## 3. Put it in its place

- **Mac.** Unpack it with `ditto -x -k <file> <folder>` and move `Slop Machine.app` to `/Applications`, or to `~/Applications` if that needs an administrator. An older one goes to the Trash first.
- **Windows.** In PowerShell: `Expand-Archive -Force <file> "$env:LOCALAPPDATA\Programs\Slop Machine"`. Then show the user that folder: `explorer.exe "$env:LOCALAPPDATA\Programs\Slop Machine"`. Exit code 1 is normal there.
- **Linux.** Unpack it in a folder where it can stay, such as `~/.local/opt`.

Leave the `SlopMachine` data folder alone, also in an update: the user's chats and projects are in it.

## 4. The user opens it

Don't open it yourself: the app would run with the settings of your session, and could end with it. Tell the user how:

- **Mac:** double-click **Slop Machine** in Applications.
- **Windows:** double-click **Slop Machine.exe** in the folder you opened. The program isn't signed, so Windows may warn. **More info** > **Run anyway** opens it, if they want to.
- **Linux:** in the `slop-machine` folder, right-click **open** and choose **Run as a Program**. From then on it is in the applications menu. Without a desktop, see [below](#linux-without-a-desktop).

The app opens in their browser. It has no window of its own, and it starts by itself when they log in. If they close the page, opening the app again brings it back.

The first page asks whether this is their main computer. With only one computer, it is. After that they write in the **Shop** what they want built. Nothing is built before they say yes to the card that comes back.

Don't answer the app's questions or change its settings for them.

## Linux without a desktop

All of the above counts there too. This is different:

- **Packages.** `sudo` asks for the user's password, which only they type, in their own terminal. Give them the line, such as `sudo apt install git bubblewrap socat`, and look at `git --version` afterwards: some systems have one that is too old. If you work over SSH, they first sign in to that computer the way you do.
- **Sign-ins.** Also in the user's own terminal on that computer, one line at a time. `codex login --device-auth` shows a link and a code to type in there. `claude auth login` shows a link, and the page behind it gives them a code to paste into the terminal. The links open on any of their computers or phones.
- **Opening it.** The user types `./open` in the `slop-machine` folder. It prints a link that works once, for two minutes. Over SSH it also prints an `ssh` line that brings the page to the computer they sit at. They run that one there, in a second terminal, leave it open, and then open the link in their browser. Another `./open` gives a new link. The link signs in to the app, so don't ask for it.
- **After a restart** the app starts with the computer, before anybody signs in. If **Start on login** in **Settings** > **App & storage** says that the system refuses this, give the user `sudo loginctl enable-linger $USER` for their terminal, and have them switch the setting off and on again. Where that isn't possible either, such as without systemd, they type `./open` after each restart.
- **The first page.** Such a computer usually works along with a main one. Then they choose that, and type in the address and the code that **Settings** > **Computers** > **Add a computer** shows on the main computer. Both have to be in the same network, with the same version of Slop Machine and the same Codex and Claude accounts.
