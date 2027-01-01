# Several computers

Your computers can share the work on your projects, as many as you like. One is the main computer. The chat, the plan and your project folders are there, and all finished work comes together there. Tasks run on every computer, the main one too.

## Add a computer

1. On the other computer, install the same version of Slop Machine, and Codex or Claude Code (see [Requirements](install.md#requirements)). Sign in to the CLI there, with the same account as on the main computer.
2. On the main computer, press **Add a computer** in **Settings** > **Computers**. It shows an address and a code, which works for ten minutes and for one computer.
3. Open Slop Machine on the other computer, choose **This computer works along with another one**, and type in the address and the code. If it was set up before, first press **Change** in its **Settings** > **Computers**. That works as long as it has no projects.

Both computers have to be in the same home or office network. The main computer answers there only while it shows a code or other computers belong to it, and only to those. The connection is encrypted. They pass on tasks, files, the names of programs to install, and how to start the [MCP servers](mcp-servers.md#on-your-other-computers) that you allowed for a project. Such a server can write only where the agents on that computer can. All other commands are chosen by the agents on the computer where they run.

## What runs where

A task runs on one computer, with its checks and its Reviewer, in a copy of the project there. The app gives it to the computer with the most free processor power and memory. What counts is how much is free, and not the share: a strong computer that is half busy still goes before a small idle one, such as a Raspberry Pi. The small one gets a task when the others are full. A computer that you added gets none if it has less than 3 GB of memory. When its worker only waits for its turn at something that one agent at a time can use, such as the screen, the task moves to another computer that can do it, if that one has clearly fewer of the project's tasks or none, and goes on there from where it was. The **Worker limit** counts the workers on all computers together.

Builds, full tests and other long commands take turns on each computer: one at a time for every two processor cores and every 5 GB of memory it has. The others wait, and the project shows it.

Another computer only gets tasks of projects that can be worked on there. You don't have to set that up: the first time a project has work, an agent on the other computer, the Scout, tries it out in a copy, with what is installed there and the programs that the app installs for the project. A missing program that the app [can install](settings.md#missing-programs) is no reason against that computer: the app installs it once a task there needs it. Neither is one that can't be installed there, as long as there is other work: the tasks that need it go to another computer. Until the Scout says yes, the project's tasks run on the main computer, except one that needs something only the other computer has: that one waits for the answer. When the agent can't find out, such as without any allowance left there, the app asks again after an hour. **Runs on**, in the project's settings, shows for each computer whether it can work on the project and what is missing. A single task that can't be done there goes to another computer; only the third in a row counts against the whole project, unless you chose that computer yourself. An MCP server that doesn't start there never counts. When you have installed that, press **Check again**. **Runs on** can also name one computer, and then all of the project's tasks run there. That is for a project so heavy that it slows down the computer you work on.

Programs that Slop Machine [can install](settings.md#missing-programs), it installs on the other computer too, just before a task there needs them, or when an agent there finds one missing during its work. When that doesn't work there, the task goes to another computer, and for an hour so do the others that need this program. Other programs that your projects need, such as a database or one with a licence, you install there yourself. It also has its own access level. The web servers that a project has among its [MCP servers](mcp-servers.md#mcp-servers) work on every computer: the main one makes the calls for the agents there, and the address, the keys and the sign-ins stay with it. One that is a program is started on the computer where the agent works, without any setup there. If [it doesn't start there](mcp-servers.md#on-your-other-computers), a task that needs it goes to another computer. When an agent there has to [ask you first](mcp-servers.md#which-tools-agents-may-use), the card is in the project's chat as always. A task that needs more than a computer has goes to another one. A usage limit is the same on every computer, because they [use the same accounts](#the-same-accounts-everywhere): the task goes on with the other provider, or the project waits, as on the main computer.

When a later task builds on files that another one [finished for you](delivery.md), the app sends them to the computer that needs them, which can take some minutes for very large ones: one computer can pack a program, and the others try exactly that one.

**Settings** > **Computers** lists all of them with what they do now and how busy they are. In a project's **Now** tab, every agent at work has its computer behind its model, and so does the Scout that tries the project out on another one. When a computer is switched off or can't be reached, another one takes over its tasks after ten minutes and goes on from where they were. While the main computer is off, the others wait for it. **Remove** ends its connection for good.

## How much of a computer agents may use

Under each computer in **Settings** > **Computers** stands how much of it the agents may use, which is all of it until you change it. Press **Change** and set how many processor cores and how much memory they may have, for example to go on using the computer yourself. You can do it on the main computer for each one that is connected, or on that computer's own page.

It counts for the agents and everything they start there, in all projects together. The app keeps to it by starting less at once. A worker counts as two cores and 3 GB, and a long command as two cores and 5 GB. What doesn't fit yet waits, and tasks go to another computer first if that one has room. At least one worker and one long command can always run. What runs already when you lower it goes on to its end.

- **The processor on Windows:** all programs of the agents together never get more than the cores you set.
- **The processor on Linux:** they run on only as many cores as you set.
- **The processor on a Mac:** macOS has no such limit, so the app slows the agents' programs down for moments whenever they use more than the cores you set. On average they stay at the limit. With only very few cores they can go a little above it.
- **The memory:** a program that needs more than expected can go above it on every system, because many programs crash when they get no more memory.

The app itself, the lead and the Reviewer don't wait for a place, but they need little. What you open yourself, such as a finished game, isn't limited. The page shows how busy the whole processor is and the agents' part of that, such as **Processor 97% (agents 74%)**. The rest are other programs, such as your own or a virus scanner that looks at the files the agents write. The **Worker limit** is something else: it says how many workers there are at once on all computers together.

## Write less to the SSD of a Windows PC

Every task works in its own copy of the project. On a Mac these copies share what is the same. Windows can do that only on a special kind of drive, so on a normal one each copy is written to the SSD in full. For a large project that can be many gigabytes for each task.

On a PC that helps, Slop Machine can set up such a drive for its copies. Its page offers that when the PC has Windows 11 version 24H2 or newer and at least 80 GB more free space than the app [keeps free](settings.md#updates-start-on-login-keep-awake-and-storage) anyway. Unless you changed that, it takes about 180 GB free on a 1 TB disk, and 130 GB on one of 500 GB. Press **Set it up** and say yes when Windows asks for your permission. Windows says there that the publisher is unknown, because Slop Machine has no paid signature on Windows. With **Not now** nothing changes, and you find the offer in the same place later.

- **What you see.** A new drive appears in Explorer, such as W:. It is really one file on C:, which grows to somewhat more than the most that was on the drive at once, to at most 200 GB, and doesn't get smaller by itself. So that it uses freed room again, Windows runs a short task every hour, **Slop Machine drive W** in its Task Scheduler. It goes together with the drive. When C: gets too full, the PC gets no new tasks, as without the drive. Keep nothing of your own on the drive, and don't eject it in Explorer.
- **What goes there.** Only the folders that tasks work in, their temporary folders, and what the app keeps to begin the next ones faster. So a test that copies the whole project to a temporary folder writes less too, if it copies with Windows' own means, such as `robocopy`. Tasks that have begun already finish where they are. The first task of each project takes longer after that, because it gets everything anew.
- **What is shared.** Files of at least 16 KB in the folders that Git leaves out, such as a program's import cache. They are nearly all of a large project's data. Smaller ones are written, because sharing them would spare the SSD nothing.
- **When the drive isn't there**, such as after somebody ejected it, the PC gets no tasks, and both computers' pages say so. Press **Bring it back** on the PC's page. Its tasks then go on in their folders. What they have handed over is on the main computer, and after ten minutes another computer goes on from that. What they did since then is only on the drive. If you press **Go on without it**, that is gone for good.
- **Undo** in the same place. New tasks have their folders on C: again at once. When the last one on the drive is over, press **Take it away**, and the drive and its file are gone. With something of your own on the drive, the app first asks you to move that somewhere else.

## The same accounts everywhere

The main computer works only with computers that use the same Codex and Claude accounts as it does. If Codex or Claude is signed in with another one there, such as your private one, the main computer refuses that computer: it gets no tasks at all, and what its agents were doing stops and goes on later, there or elsewhere. A workspace or organization counts as part of the account. When Codex or Claude is signed in on only one of the computers, that is no reason: its agents then work only there.

Both computers' pages then say which account each of them uses and what to do. On the other computer, open a terminal and sign out and in again: `codex logout`, then `codex login`, or `claude auth logout`, then `claude auth login`. Slop Machine notices the new sign-in within a minute or two, without a restart, and the computer gets tasks again. **Settings** > **Computers** always shows the account of every computer, so you can see it before anything goes wrong. With an API key the app can't tell whether both computers have the same one, so it says that instead.

## Say which computer does something

You can ask for a computer in the project's chat, such as "do this on the Studio PC", with the name it has in **Settings** > **Computers**. The lead then has that work done there, also when it was begun on another computer. Without such a wish the app chooses. When that computer is away for more than ten minutes, the main computer does the work, and when it can't do it, the lead tells you why.

To have all of a project's work done on one computer, choose that one under **Runs on** in the project's [settings](settings.md#access-cards-and-project-settings). What you ask for in the chat goes before it.

## The page on the other computer

The other computer has no Shop and no projects. Its page shows which computer it belongs to, what it does now and how busy it is. There you set:

- its **Access level**, which counts for everything agents do on this computer, whatever the project's own level is. The levels are [the same as a project's](settings.md#access-cards-and-project-settings), and it starts at Low;
- its **MCP servers**, such as one that works with a program on that computer. Setting one up here allows all its tools for every project that runs there, and no card asks. The servers of your projects work there without it, so you can leave this empty. When one has the same name, the agents get the project's if it is a web server, and otherwise the one you set up there;
- **Disconnect**. The main computer then takes it off its list, and another computer goes on with its tasks. After that you can connect it again with a new code, or make it a main computer of its own.

It also shows whether Codex and Claude are signed in there, and with which account. **App & storage** and **About** are the same as on the main computer, but the main computer's switch for the [debug logs](settings.md#updates-start-on-login-keep-awake-and-storage) counts here too. What this computer writes also goes to the main one, so you can look for a fault there. What it wrote while the main computer was off follows when that is back, for up to three days. Both need the same version of Slop Machine: with different ones no tasks go there, and both pages say which version each has. That puts itself right: once the main computer has a new version, this one gets the same one from GitHub, also when it was off at that time. If it can't, the main computer's **Computers** page says why, and it tries again every half hour.
