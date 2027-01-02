# Settings

## Access cards and project settings

**Settings** > **Projects** lists your projects with their access level and worker limit. Click one for its own page. **Settings** in the project's header and `/model` open that page too, and **Open the chat** leads back. It holds:

- **Name and icon**: how the project appears in the sidebar. The icon is an emoji, a picture of yours or the first letters of the name. The folder keeps its name.
- **Cost profile**: follow Settings, or choose one for this project.
- **Worker limit**: share what the other projects leave, or give this one its own.
- **Connected projects**: the projects whose leads can [ask this one's lead](projects.md#the-project-chat) something or for a change, and the other way round. Connect one here, or press **✕** to end it. Projects that aren't connected can't ask each other anything.
- **Runs on**: which of your computers do its tasks, once you have [more than one](computers.md#several-computers).
- **Folders**: add or remove the project's repositories.
- **MCP servers**: for each server, what the lead and the workers may do with it: **Off**, **Ask first** or **Everything**. Press a server's name to [decide about single tools](mcp-servers.md#which-tools-agents-may-use).
- **Access level**: what agents may use on your computer. Each level adds to the one before:
  - **Low: the project only** (the default). Agents work in a sandbox. On Windows, their commands and checks run within the limits of [commands outside the sandbox](safety.md#commands-outside-the-sandbox) instead, as with Medium.
  - **Medium: also your programs.** Agents' commands and checks also run outside the sandbox, for tools that need system services, such as a game engine's editor. They can then read any file your account can, but still write only in their own folders.
  - **High: also your sign-ins.** They run with your real home folder too, so tools find their licences and sign-ins. They can't change it. The project's code can then read your other sign-ins too.
  - **Full: everything, no protection.** Nothing limits what these commands change or delete, in any file your account can change. Some programs need it because they talk to another program that is already running, which Windows otherwise refuses. Choose it only on a computer that holds nothing you would miss. The settings ask once more before they turn it on.
- **Upload finished work**: Default, Allowed or Not allowed.
- **Remove project**.

The access level is Low and all switches are off by default. They apply only to that project. A new access level counts from the next command, other changes from the next turn.

When work needs a setting that is off, the chat shows one card, such as "This project needs Unity on your computer. Allow it?", with **Allow** and **Deny**. It says what allowing means for you. Only a button answers it. **Allow** turns the setting on at once, or sets the access level the card names, and the settings show it too. Changing it there yourself also settles the card. Only the parts that need it wait; the rest keep running. With **Deny**, the lead plans without it. A **Deny** on uploading during a delivery delivers on your computer only.

The same kind of card asks before an agent uses one of your own skills: "An agent wants to use your own skill X. Allow it?", with **Allow** and **Deny**. **Allow** copies the skill into Slop Machine. After **Deny**, the work goes on without it.

## Missing programs

When a project needs a program that isn't on your computer, or only an old one, Slop Machine installs it. The start card lists such programs, and **Start** allows them. When a later milestone needs another, or an agent finds out during its work that one is missing, a card asks with **Allow** and **Deny**. That agent then goes on where it stopped. When [several computers](computers.md) share the work, your yes counts for all of them: each one that gets a task with this program installs the same version of it. After **Deny** the work goes on without it, and the lead says what is missing.

The programs go in a folder of the app's own, without a password, and nothing else on the computer changes. Only agents and the app use them, and they come before a program of yours with the same name. The app uses [mise](https://mise.jdx.dev) for this, a free tool that knows about a thousand programs, and downloads it (about 80 MB) when a project first needs one. PHP comes without its MySQL and GD extensions.

What can't be installed this way, such as a program with a licence, the lead explains step by step in the chat.

## Usage and provider switching

The Shop's right side shows each provider's usage windows with the percentage left. Hover for the reset time. Old or low readings are marked.

**Settings** > **Providers & limits**:

- Each provider's CLI, version and sign-in, and what to type if something is missing.
- **Reserve** per provider (default 5%). At or below it, no new workers start on that provider.
- **Switch workers on limit** (default on): a worker that hits a limit starts again on the other provider. When it's off, the project waits: "The AI allowance is used up for now. Work goes on by itself on Monday at 15:04." The lead goes on with another provider too, except when a limit stops it in the middle of a turn: then it waits. If your allowance is back earlier, for example because you changed your plan, the work goes on within a minute or two.

On [your other computers](computers.md#several-computers), the main computer's choice for the last two counts.

## Models and cost profiles

**Settings** > **Models & cost** holds three profiles: **Budget**, **Balanced** (default) and **All-in**. A profile decides how much the agents put into the work. Which models it may use is up to you, and all three can have the same: in the table you set for each the allowed models, the most effort for parts, the lead model and its effort, and the small-edit model. A project follows the app's profile unless you choose another for it. Providers are treated as equals: the lead picks models by fit, with remaining usage as one input.

This is what a profile tells the lead, the workers, the Reviewer and the Tester:

- **Budget**: reach the goal in full with as little usage as possible. The lead plans few parts with the smallest allowed models that can do them, and everyone reads only what they need and takes the first simple way that works. Nobody saves on what you asked for, on the check or the review, or on fixing what they find.
- **Balanced**: take the time for what is hard or risky, and get simple things done quickly.
- **All-in**: the result counts, not the usage. The lead picks the most capable of the allowed models, and everyone looks deeper, compares several ways, tests more than they have to and goes over the result once more, as deep as the size and the risk of the work call for. This takes longer. They still add nothing you didn't ask for.

After you change the profile, the lead follows it from its next turn, and workers from their next part at the latest.

The models and their efforts are the ones your CLIs offer. The lead model **Automatic** never picks a small model, on any profile. It goes to the provider with the most usage left and takes, of its models that you allowed, the one that comes first in the table. That is the order of the CLI itself, which begins with the model that the provider recommends. **Budget** also lets each provider's default model lead without a tick, as long as you haven't changed its models. A lead model you choose yourself is always used. You can't remove the chosen lead model from a profile's allowed models; switch the lead model first. To keep a project on one provider, give it a profile whose models all come from that provider.

## Updates, start on login, keep awake and storage

- **Settings** > **About** shows the version, commit and CLI versions, and opens the [website](https://tkrisee.github.io/slop-machine/). With **Check for updates** on (default), the app checks GitHub for a new release a minute after starting and then twice a day, and shows its release notes. **Check now** checks at once. Nothing is installed before you say so.
- **Update now** gets the new version, puts it in the old one's place and starts it. The page comes back by itself. It first waits for a moment when no agent has been at the same thing, such as a test, for more than 6 minutes. Until then everyone goes on working. It waits two hours at most. Then the agents write down where they are and stop, after 3 minutes at the latest. A test that hasn't ended by then starts over after the update. **Don't wait** does this at once, and **Cancel** calls the update off. Then everything goes on as before, and what you had paused stays paused. Your [other computers](computers.md#several-computers) follow by themselves. The app only takes the file whose checksum GitHub lists, and on a Mac only one with Slop Machine's own signature. If anything goes wrong, or the new version doesn't start, the old one is back, and the page says why and has a **Download** button. A version that you download and open yourself also takes over from the one that runs.
- **Start on login** (default on) adds the system's own login entry for the installed app: a launch agent on macOS, an autostart entry on Linux, a Run entry on Windows. On a Linux computer [without a desktop](install.md#without-a-desktop) the app starts with the computer, before anybody signs in. The entry is renewed at each start and starts the app in the background, without opening the browser, with the `PATH` of its last start (on Windows, the one you have by then), so the provider CLIs are found. An app started with `--enable-agent-runs=false` also starts that way at login. A build or data folder in a temporary folder, such as a test run or a preview, is never registered.
- **Keep the computer awake while working** (default on) keeps the computer from idle sleep while agents work, using the system's own tool: `caffeinate` on macOS, `systemd-inhibit` on Linux, the power request on Windows. Closing the lid still sleeps.
- **Debug logs** (default off) write down everything the app and its agents do, for finding a fault: see [Debugging](../ARCHITECTURE.md#debugging). The switch works at once. The files are in the `debug` folder of the app's data, which **Open the folder** shows, and each goes after three days. They hold your projects' content, so send them only to someone you trust. A long day of many agents can fill a gigabyte. The switch counts for your [other computers](computers.md#the-page-on-the-other-computer) too: theirs come to this folder within seconds, each computer's in a folder with its name.
- **Settings** > **App & storage** sets the port (default 47800, used from the next start; another free port is used when it's taken). It shows how much space app data uses and sets the free-space floor. **Automatic** is 20 GB, a tenth of a disk over 200 GB, or a fifth of one under 100 GB. When free space falls below the floor, new work waits and the Shop shows "Waiting for free disk space".

## Daily backup

In **Settings** > **App & storage** you can choose a folder for backups, best on another disk or on your network storage. It can't be in a project. On a Mac those are in `/Volumes`, where **Browse…** begins. On Windows, type the drive, such as `Z:\`. The app makes a backup there at once, then one each day while the agents go on working, and **Back up now** makes one when you like. The first takes a while; after that only what is new is copied. The last seven days are kept, in the folder `Slop Machine backups`. Several computers can use the same folder, because each keeps its own there.

In a backup are your chats with their files, your projects with their plan and history, the `Finished` folders, rules, settings and skills, and the agents' work up to what they last saved. These don't come back from it:

- sign-ins and keys that the app keeps, such as those for GitHub and MCP servers;
- files that Git ignores, such as `.env`;
- your own changes in a project that aren't committed yet;
- the work of other computers that they haven't sent back yet.

**Anyone who can open the folder can read your chats and your projects.** The backups have no password, so none can get lost.

A backup that doesn't work is tried again each hour, and the page says why it failed. When a project can't be read, for example because its disk isn't connected, the others are still backed up. After three days without a complete backup the Shop tells you.

The backups are made with [restic](https://restic.net), which the app gets by itself.

## Move to another computer

With a daily backup your projects can go on on another computer, for example when this one breaks or you get a new one.

1. If the old computer still works, press **Back up now** there. When that is done, switch off **Start on login** in **Settings** > **App & storage** and press **Stop**.
2. On the new one, install Slop Machine and what it needs (see [Requirements](install.md#requirements)), sign in to Codex or Claude Code, and connect the disk or the network storage with the backups.
3. Open Slop Machine and choose **Begin from a backup**. Pick the folder with the backups. The page lists them with their date and their projects, and the latest one is chosen already. Press **Begin from this backup**. The app gets everything back and starts again by itself.
4. The page then shows whether Codex and Claude are signed in. No agent works yet. Press **Go on here** when the old computer doesn't work on the projects any more: two computers with the same projects would undo each other's work.

The projects go in the new computer's **Default projects folder**, each with its history, and the tasks go on from what the agents had last saved. Sign in to GitHub and to your MCP servers again in **Settings** > **MCP servers**. Programs that the app had installed for your projects are installed again by themselves, in the same version, unless there is none for the new computer's system. When you press **Go on here** before that is done, the agents begin after it. What a project gets by a command of its own, such as the packages in `node_modules`, isn't in a backup, because Git ignores it. If other computers worked along, press **Disconnect** on each of them and [add them](computers.md#add-a-computer) to the new one. The new computer makes no backups until you choose a folder for them there; it can be the same one.

When a project's folder couldn't be read for a backup, the page says so, and an older backup may have its files. If you begin without them, the Shop says where to put the folder.

A backup from a Mac also goes on on Linux, and the other way round, but none goes between those and Windows. When it needs another version of Slop Machine, the page says which one: install that, begin from the backup, and update after that. Only an app without projects can begin from a backup. If you have already chosen what the new computer is for, **Begin from a backup** is in **Settings** > **App & storage** too. When it fails or you quit the app in the middle, the new installation is as it was before, and you can begin again. The backups themselves stay as they are.
