# Slop Machine architecture

Read this before you change the code. It describes how Slop Machine works today and the rules every change follows. `docs/` describes every user-facing feature. `contract/api.md` is the HTTP and event API. Those files and this one are the whole documentation.

## The big picture

Slop Machine is one Go program, `cmd/slop-machine`, that runs on the operator's computer on macOS, Linux and Windows.

- **The server** (`internal/server`) listens only on IPv4 loopback and serves the API and the web UI.
- **The web UI** is Preact and TypeScript in `web/src`. Vite builds it into `web/dist`, which the binary embeds when it is built with the `frontend` tag.
- **The store** (`internal/store`) is one SQLite database in the app's data folder.
- **The project engine** (`internal/project`) runs every project's work.
- **The bench** (`internal/bench`) is where agents work. The engine decides what a part needs and what its result means; its bench makes the part's folder, opens the agents' sessions in it, and runs their commands and their check. See "The bench".
- **The agents** are the operator's own CLIs, Codex and Claude Code. The app starts them and drives them (`internal/runner`). It never calls a model API itself.
- **Git** does all the version control. The app runs the operator's own `git`, with their config, hooks, SSH agent and credential helpers (`internal/workspace`).
- **GitHub's MCP server** opens and merges pull requests there, for an operator who is signed in to it (`internal/githubpr`). All that is GitHub's own about them is in that package, and everything else works with any host.
- **mise** installs the programs a project needs and the computer doesn't have (`internal/tools`).

`cmd/slop-machine/main.go` wires everything together. In order, it:

1. takes the data-folder lock (`.instance.lock`), so a second start only asks the copy already running to open the browser, through a local socket (`launcher.go`);
2. opens the store;
3. listens on the saved port, or on any free port;
4. opens the skill library;
5. probes the CLIs (`providers.go`). The app starts without them too;
6. starts the engine (`agents.go`);
7. prints or opens a one-time sign-in link.

`make build` builds the real app. `make build-service` builds without the UI, and agents stay off in that build unless you pass `--enable-agent-runs` (`startup_development.go`, `startup_frontend.go`).

### Updates

`update.Installer` does the work after **Update now**, in this order:

1. It asks GitHub for the newest release, or on a computer that helps for its main one's version, and downloads this system's archive, from an address it puts together itself. The file has to have the SHA-256 in GitHub's list. On a Mac the unpacked app also needs the signature of the own team. The new program has to run and say its version.
2. It closes the `update.Gate`. Every turn that the engine starts passes it in `Engine.ask`, on whatever computer it runs, and waits there from now on. A turn that has begun ends normally. What a turn uses up is passed before that: a time limit, the messages that a worker reads at its start, a try at a repair (`Gate.Admit`). A step that has a turn in it and is only saved at its end, such as adding a finished part to the project with its conflicts, counts as one turn (`Gate.Hold`). **Don't wait** (`Installer.Hurry`) tells every turn to end soon, as Pause now does (`Engine.Hurry`), and after `update.Grace` the app ends with those that still run. Nothing is paused or saved for this, so after the restart everything goes on as after any other.
3. Once nobody has worked for three seconds, the old app moves to `.slop-machine-update` beside it and the new one to its place: two renames in one folder. A Mac app is a folder, so libraries that replace one file don't help here.
4. The app ends. When the lock, the database and the port are free, the old process starts the new version with its own arguments and `--updated-port`, so that the open page finds it again (`cmd/slop-machine/update.go`). It stays until the new one has written `.up` into the data folder and has run for five seconds. If that doesn't happen within two minutes, or if agents can't work with the new version but could with the old one (`AgentProblem`, `noCLI`; a missing sign-in doesn't count), it puts the old app back and starts that with `--update-problem`.

A release that can't read the data of the one before it is undone by the last step.

No computer tells another one to update. A helping computer sees the main one's version in each greeting (`link`). When that is a newer release than its own, and still is ten seconds later, it does all of the above by itself (`keepUp`), so it only ever installs a release from GitHub, and never a newer one than the main computer has. Why it couldn't goes back in its greeting (`Problem`), for the main one's page. The main computer goes first: if its update fails, nothing has changed anywhere.

### Debugging

While **Debug logs** are on in Settings, or in a run started with `--debug`, `internal/debug` writes to `debug/` in the data folder, for people and agents who look for a fault. The switch works at once, also for agents already at work: each time the logs go on, new files begin. While they are off nothing is written, and the page (`web/src/debug.ts`) tells the app only its errors, which the app drops.

- `<start>-app.log` is what the app did, one line each: requests, turns with their model and folder, what a running turn was told, errors that the app's own tools answered with, commands and checks, `git`, GitHub and mise, each with how long it took. Lines with `msg=page` come from the browser: errors, how long loading took, when the page came back into view and when it stood still, but never what is typed.
- `<start>-<role>-<n>.jsonl` is the whole talk with one agent process: `about` it, `to` it (prompts, messages) `from` it (tool calls, results, answers) and `error`, what it writes to its error output. All Codex sessions share one process and so one file, `<start>-codex-<n>.jsonl`. After a new sign-in the next ones get a new process. A line over 256 KB, mostly a picture, is cut. The operator's Codex settings are left out, and what looks like a token is hidden, also in the app's own log. That can't catch every secret of a project.

To read what a Claude worker did, for example:

```sh
jq -r 'select(.from.type?=="assistant") | .at + " " + (.from.message.content[] | .text // .thinking // (.name + " " + (.input|tostring)))' debug/*-worker-*.jsonl
```

The main computer also has the logs of the others, each computer's in `debug/<its name>-<its ID's first letters>/`. A helping computer writes them while the main one does, which it hears with every `doing` and saves as its own setting, so that its next start is in them too. Every five seconds it sends what is new (`sendLogs` in `internal/remote/helper.go`), one small piece at a time between the agents' messages. In each conversation it first asks where the main computer's copy of a log ends, so what was written during a break or a restart follows. While the main computer's disk is too full, the logs wait.

What is older than three days goes when the app starts or an agent does, on every computer. The files hold the project's content, so keep them to yourself. Keys and the account's email address are left out. New code logs with `slog.Debug`, or `defer debug.Took(…)(&err)` for a step.

### The data folder

The data folder is `<user config dir>/SlopMachine`, or the folder `--data-dir` names. It holds:

- `agentchat.sqlite3`: the store. The app was called Agent Chat before, and names that existing data or running agents depend on stay: this file, `refs/agentchat/`, `.agentchat-work`, `.agentchat.json`, the `Agent-Chat-Change` trailer, the credential store's service on Linux and Windows, the login item, the session cookie and the name of the tool server;
- `context/`: a folder for each project (`Store.ProjectDir`) with what the app writes for agent turns, such as the `context.json` packet and operator-changes inputs, and with the files from its chat under `files/`. It goes with the project;
- `worktrees/`: the worker copies, the copies for reviews and conflicts, and the package caches (`p` and 9 characters, short because Windows stops most programs at 260 characters): one for each project, and one for each command server that a project uses. On macOS their names end in `.noindex`, so Spotlight leaves these many files alone;
- `checks/`: the scratch folder of each check run;
- `skills/`: the skill library, one folder per skill;
- `tools/`: mise and the programs it installed;
- `allowed/`: which programs the operator said yes to, and the version of each;
- `backup/`: restic's cache and, while a daily backup is made, its picture of the moment;
- `backup-coming/` or `backup-arrived/`: a backup that this installation begins from, until the next start;
- `debug/`: the debug logs, once they have been on.

Each run and each agent turn gets its own temporary folder, `/tmp/ac-<hash of data folder>-…` (`internal/checkscratch`).

## The life of a request

### 1. Chat message to the engine

`POST /api/send` saves the operator's message (`store.Send`) and then calls `Engine.Wake`. The database is the outbox. A message is pending until a row in `handled_inputs` marks it handled. `Store.PendingProjectInputs` lists the pending ones, and `SaveProjectState(…, inputs, …)` marks the messages a turn heard handled in the same write that saves the state.

`Engine.Run` (`internal/project/engine.go`) is the single loop. Each time it wakes, it:

- loads every project's state;
- starts control messages, which carry an action (`handleControl`: stop, pause, pause-now, resume, remove). The customer pressed a button and wrote nothing, so no agent can answer it (`Post` in `internal/store`). Agents read Stop, Pause and Resume with the chat, as a line without a number that says what the press means (`pressed` in `chat.go`): one who starts afterwards would otherwise take an old pause for a current one. Stop and Remove cancel the project's running job. Pause lets its running turns finish, and `ask` starts no new one. Pause now is a Pause that also tells them to end soon (`pauseSwitch.now`, `endings` in `turns.go`) and does what Stop does to the jobs that still run after `update.Grace`. A worker that was told reports `blocked` with a summary for whoever goes on. That is no failure and nothing for the Lead (`workerReport.paused`): the summary stays in the part's thread, and the part's next worker reads it at its start (`store.PartReport`). A running build takes Pause, Pause now and Resume at once (`toBuild`), so the chat goes on meanwhile;
- starts the one answer to `/status`, `/how`, `/why`, `/teach`, `/learn` or `/approved` (`answerOnce`), which runs beside the project's work. A tagged worker that is running answers `/status` itself;
- starts Shop messages (`intake`);
- hands every waiting chat message to its agent (`handOver`), and starts a Lead turn when some wait for the Lead (`talk`);
- starts the Tester of a project that was just imported (`tryOut`), and the agents that find out whether another computer can work on a project (`newTrials`);
- applies what such a turn changed (`applyHanded`), when no build runs that does it itself;
- starts `execute` for every project that is neither parked nor done. A milestone whose parts can run (`building`) goes on beside the Lead's answers, also after a restart. Other work, and work whose next step needs the Lead (`deferred`), starts once the Lead has answered what waits for it.

The loop runs at most one writer of a project's state. Other projects run at the same time.

#### The project chat

One system carries every message (`chat.go`, `inbox.go` and `talk.go` in `internal/project`, `chat.go` in `internal/store`). An operator's message, an agent's `post_message`, a Lead reply and the `message` of a worker's report are all rows in the project's channel. A message to several agents is a row for each, which the chat shows as one (`together` in `cards.ts`). The page finds the operator's tags by the rule that also highlights them (`mentions.ts`), and `Store.Send` saves the rows together: the others name the first (`CopyOf`), which has the files, and what the operator changes on one changes on all (`mutateMessage`). A row that names a member stays pending until that member has it, and so does an untagged one of the operator's, for the Lead. What the operator writes to a worker then waits for its answer (`Told`): until the worker has written to the operator, or put an emoji on that message. When its turn ends without that, it is told once more (`Remind`), in a turn of 2 minutes at most that comes last in `runPart`'s `turn` and changes nothing about its part. When its run ends without that, or the app does (`handBack`), the message is pending again, and after such a reminder it is the Lead's to answer. A press on the worker's own question needs no answer. A running Lead turn gets a message at its next tool call, and it makes none while it thinks or writes a plan, which can take minutes. When it hasn't taken a message of the operator's after 20 seconds, the message is taken back (`steerTurn`), a short turn beside it answers (`answerOnce`), and the busy turn is offered the message again with that answer (`leadLine`). Codex takes a message at once, so the app can't tell there whether the turn has read it. An agent's row that names no one is for the operator: no agent is handed it, and any agent can look it up with `read_chat`. With `find` it searches all that agents see of a message, and what workers reported in their parts' threads, of every milestone too (`find.go` in `internal/store`). The Reviewer gets no reports, because it looks without what the worker says about its own work. Agents read each message with its number (`seq`), its time and its reactions (`chatLine`). The one that a message is for also reads all of what it is a reply to, with that message's files (`leadLine`): it can be from long ago. An emoji they send `on` such a number, with `post_message` or in a Lead reply, becomes a reaction instead of a row (`Post` in `store/chat.go`). Words `on` a number are an answer to that message (`reply_to`): the chat quotes it above them, and highlights an answer to the operator. With `ask`, a `post_message` to the operator is a question card with the agent as its author, so it stays in the Inbox until it is answered. A button, an emoji or a reply answers it (`answerTo` in `store/messages.go`), and the answer goes to the agent who asked, or to the Lead when that one has finished. Several agents may answer one message of the operator, but not with the same: the first time an agent answers one that another has answered, `post_message` posts nothing and returns that answer (`OthersAnswer`), so that the agent writes only what is new. An agent's reaction waits for nobody and wakes nobody. The operator's goes to the running turns of the message's author and of the Lead (`Reacted` in `inbox.go`), with what the operator last wrote on that message, which the author may not have got; it starts no turn, and the others read it with the chat. The app itself writes to the Lead in three cases: a project can use another MCP server, after it was switched on or after the sign-in it was waiting for (`announceMCP` in `store/mcp.go`); a part stopped (`partStopped`); or workers are free (`offerWork`).

`addressee` decides who gets a message: the worker it names while that worker's part is unfinished, and otherwise the Lead. The Lead also gets what the operator writes to a worker who can't go on: the work is stopped or paused, or its part waits for an answer or for the Lead. `instead` is that rule and gives the reason. At each look at what is pending, `InputsFor` first keeps it on all of the operator's messages at once, before anyone gets one, so the chat can say it for good and from the start. Of the rows of one message the Lead gets only one. The others name it (`With`) and are handled with it (`markInputs`), and the Lead reads the names of all of them on it (`NamesOf`), unless their agent can go on before the Lead has it. The reply bar tells it beforehand from what the page knows (`reaches.ts`). A part that rests for another one goes on with the operator's message, like with any other.

| The member | How it gets the message |
| --- | --- |
| is in a running turn | `handOver` steers it into the turn (`runner.Turn.Steer`): Codex takes it at once, Claude at its next tool call, except the one that hands in its answer. A `run_host_command`, `run_check` or `make_picture` that runs then returns early, so it answers at once, and the command goes on: a later call gets its result (`mcpproxy.Background`). A turn that ends first leaves it pending. News of a connection waits for the Lead's next turn, whose session has it. |
| is a worker without a turn | It starts its turn with it (`workerChat`). |
| is the Lead without a turn | `talk` runs a Lead turn beside the work. Messages that came until its session is open are read together. |

- **The Lead's seat.** One Lead turn runs at a time in a project, whether it is a review, a repair or a talk (`takeLead`, `leave`). Messages it heard count as handled when its result is saved (`save(…, inputs…)`), so a turn that fails or a restart leaves them pending.
- **Edited and deleted messages.** Whoever has a message hears of an edit or a deletion like of a new message. `HeardAs` names a message together with when the operator last changed it, and every record of who has which message goes by that name, in the engine and in `markInputs`. So the changed message counts as one that nobody has yet, and nothing that was heard before the change can mark it handled. It is known that an agent has a message from the moment it was handed over (`Heard`, `TakenByWorker`) or that any agent read it in the chat log (`readBy`), not only once it is handled. `changed` (`message_menu.go`) then has the message wait again; one that no agent has read waits as it is now, or, deleted, for nobody. A changed message says so wherever an agent reads it (`chatLine`), and whoever has a deleted one gets it with its old text (`takenBack`). The chat log keeps the place of a deleted message that was read, without the text, for every agent that saw it there. An edited answer to an agent's question is the answer on its card, and without its answer the question is open again (`changeAnswer`). A deletion waits for nobody either when what came of the message is delivered, its worker has finished or the project rests since its last delivery (`workIsOver`), and an answer to a deleted message is refused (`ErrDeleted`). Nothing comes of a talk whose messages changed without its turn hearing of it: they are read again as they are now.
- **Talks never wait for the work.** A talk reads a copy of the project's state and posts its replies at once. When it changes the project (a plan, a question, an assumption), it hands a `stateChange` to the project's one job (`hand`): a running build applies it between two of its steps, and any other step stops for it as for Stop, and goes on afterwards. When the plan has moved on since the talk read it, the messages wait again. When Start was pressed while the Lead read a message, the work waits for that talk and goes by the newer start card it wrote (`applyStart`).
- **Pausing in words.** The Lead returns `pause` when the operator asks in the chat for all work to stop or pause. `speak` then queues the same control message as the button.
- **Going on after a stop.** The Lead returns `go_on` when the operator says in the chat that stopped or paused work should go on. That does what Resume does (`goOn`). A message from before the Stop can't, also when the Lead was still reading it (`ControlSeq`).
- **The Lead's questions** are answered in the chat. The Lead reads the answer like any message and names the questions a message settles in `answered`. When the operator picks one of the meanings a question offers, that press is a message too, but it carries an action (`ChoiceAction`), so the chat shows it on the card only. A question can carry `setup`: what the operator does to set up a tool the Lead needs, each step with the MCP server it is for. When a project can use a server, or can't any more, `announceMCP` tells the Lead and ticks that server's steps off or opens them again (`tickSetup`). That news settles such a question like an answer. Once the server is there, the last open step for it has an **Allow** button (`SetupSteps.tsx`), which changes the project's settings like the switches there, for the Lead and the workers. Buttons on the app's own cards go to `answerCard`, except those on the card of a tool call, which the engine has no part in (see [The MCP proxy](#the-mcp-proxy)).
- **What agents see.** Every Lead turn starts with the members, its open questions and the latest messages (`leadChat`), a worker's with what was written to and by it. `prompts/chat.md` holds the rules for writing. The app changes nothing in a message except passwords and keys (`hideSecrets`).
- **Files.** `post_message` and `note_finding` take `files`, and the Reviewer's answer has them too. The app reads them at once from the folders the agent works in or its TMPDIR (`workplace.read`), because both are gone later, and saves them as the message's attachments. An agent reads of a message's files, also the operator's, as `[attached: path]`: they are in the project's context folder, which every member can read and no command can write in. Each file is stored once: its content comes into the database, an agent's in one commit with its message, and moves to that folder before an agent reads of it (`keepFiles`, `Store.GiveAttachment`). The browser gets it from where it is (`Store.AttachmentContent`). A project's first request names its files the same way; it stays in the Shop, so the project gets files of its own. A file whose whole path the operator typed in a message (`SendInput.Typed`, `Store.writtenFiles`) is an attachment too, with its path for a name in the database and no content there (`Attachment.Path`): the browser and the agents read it where it is, however large, and nothing of the app's writes or deletes it. Names can have spaces, so the longest one that is there counts. Files in a project's own folders are left out, because every agent has a copy of those. A start makes the database file smaller when most of it is empty (`shrink`).
- **No long silence.** The customer can't tell long work from a hang. Once a minute `checkIn` (`checkin.go`) looks at the running turns with a seat: where all of a project's have written nothing for 10 minutes, it steers the one that has been silent the longest to say how far it is, with the time and when its turn began, because an agent has no clock. For the same reason a command's result says how long it took. An agent that takes the question works, whatever it answers. One that doesn't take it for another 10 minutes, though a command of the app's doesn't hold it up, may be stuck, and the app says so in the chat. While a card asks about a tool call, nobody in that project is asked. It never stops a turn itself. Codex takes every message at once, so there only the time in the line shows a hang.
- **Free workers.** Once a minute `offerWork` (`checkin.go`) looks whether a worker's place has been free for 5 minutes while the milestone is still being built. Then it asks the Lead, once for each milestone, what can begin of the next one (see [Early parts](#4-running-a-milestone)). A plan that answers only this can't add to the current milestone (`readChat`).
- **Leads of connected projects** write to each other (`connected.go` in `internal/store`). The Lead names the other one as "Lead of" and its project (`addressee`): by the name, a part of it, or the `#tag` that the operator picks in the message box (`projectsFor` in `mentions.ts`, `tagOf` in the store). The tag itself sends nothing: the message goes to the Lead here. Until the operator has connected the two, `toOtherLead` asks them with a card, and **Allow** (`connect`) sends the message that waits on it. The pairs are in the settings (`connectedProjects`). Each message is a row in both chats: the sender's is handled at once, and the copy (`copyToOther`; its `CopyOf` is the sender's row, which has the files) waits for the Lead there. A copy that isn't about a message of that Lead's own is a question or a request (`Asks`). `answerOnce` answers it in a turn beside the work, whatever state the project is in, and the result of that turn has no plan, so another project can't start work here. For a change that turn returns a `request`: a question of the Lead's to the operator, with **Add it** and **No**. Their press is a message to the Lead like any answer, and `tellAsker` tells the other Lead what it was. The question never wakes the Lead's other turns. The first answer to it reaches the asking Lead like a worker's message, and that one can plan with it, because it asked for its own customer. Any later message counts as a new question, and a Lead can ask another project five times in an hour, counted anew when the operator writes (`mostAsked`).
- **A tool as a project of its own.** `internal/toolproject` does it, the way `internal/release` publishes. The Lead calls `offer_project` (`Desk.Tool`) with the folder that has the tool and, when not all of it belongs to the tool, the files. `FindPiece` looks for them in what is finished, and a card of kind `toolProject` asks the operator (`Store.OfferTool`). The cards are the record of what was offered: when the files of one hold all of another's, both are about the same tool, and the newest decides whether it may be offered again. A press is no message (`answerCall`), and `Look` takes each card with a yes as long as the chat doesn't say what came of it, so it also counts after a restart. `CreateFrom` makes a folder with a repository of its own and has Git write the files there from the tip of the project's own branch, as in a checkout (`checkout-index`, with an index of its own). That index has the whole project, so Git also finds an LFS rule that stands above the tool, and large files come as they are. From there `openProject` goes on as with a folder that the operator named: the Lead reads it, the Tester tries it, and the request says that nothing is to be built. `CreateProject` saves the project, the connection and a message in both chats in one write (`openedTool`). When a step fails, the new folder goes, and the message about it is for the Lead.
- **Members are general.** Anything with a row in `project_members` can write and be written to, except the Tester, which takes no messages, and the Reviewer, which only its worker can write to. A new role needs that row, `chatTools` in its turn and a `seat` while it runs.

### 2. The Shop: where a message goes

`Engine.intake` (`intake.go`) opens one Codex or Claude turn with the `Intake` schema (`contract/schemas/Intake.json`, prompt `prompts/intake.md`). It only finds out where the message goes, as a list of `destinations` with one entry for each project it is about, usually one:

- `answer`: reply in the Shop;
- `image`: make a picture, with the pictures attached to the message as references (`operatorImage`);
- `existing`: forward the message to that project's Lead (`forwardIntake`);
- `new`: open a project (`openProject`);
- `ask`: ask which project or folder is meant. The question's card is its only record: an answer runs `intake` again with the request, the question and the answer (`shopRequest`).

Only `new` and `existing` can be several, each with its own part of the message (`forward_text`), so a project's Lead reads only what is about it. One that can't be set up doesn't stop the others; the Shop then says which and why. The new ones come last, and only the last is saved with the mark that the message is handled (`ProjectInput.More`), so after a restart in between the Shop reads the message again.

`namedFolders` accepts only folders written in the operator's own words, so no agent guesses one. Without any, `freeFolder` picks a free name in the projects folder.

`openProject` then sets the project up:

- **A new folder:** `workspace.Create` runs `git init` and makes an empty first commit.
- **An existing repository:** `Attach` creates the project's private integration branch `refs/heads/slop-machine/<id>` at the checked-out tip. A project the app created uses `refs/heads/slop-machine/work`.
- `store.CreateProject` saves the project, its channel and its first `projectState` in one write, which also marks the Shop message handled when it opens no more projects.

### The start card

A new `projectState` has `Starting` set, and nothing is built until the operator presses Start. While it is set and no question is open, `executeMilestone` runs `prepareStart` (`start.go`): a turn in the Lead's own session that returns the start card with the brief, the requirements, the roadmap and the first plan (`LeadTurn.start`), or one question when the request is unclear. When the customer wants nothing done for now it returns `done` instead: `Done` beside `Starting` lets the project rest as "Ready" until a message brings work. For an imported project the turn can read its folders. What the Lead learned there goes in the brief, which every later turn gets, with what the card says about when the work is done; no document is written into the repository.

The card is an ordinary blocking question in the store with `start` set, so it parks the project like any other. Messages in the chat go to the Lead as always. Its talk can return a new card, which closes the old one (`applyStart`). When the customer says yes in the chat, the Lead names the card in `answered`; only an operator's message can do that (`saidStart`). `answerStart` takes the card's own answers: Start clears `Starting`, and a folder moves a project that is still empty (`moveProject`).

**The Tester** (`tester.go`) tries an imported project out while the Lead reads it. The loop starts it beside the project's own work and without a worker slot, so nothing waits for it. It is one turn with the `Tester` schema and `prompts/tester.md`, in the sandbox and with the MCP servers of a worker, with the time a look of the Reviewer has. It works in folders of its own from `PrepareFolders`, with every submodule, and `Drop` removes them when it ends. `flushCleanup` waits for that, because the project's state doesn't name them. Which computer it runs on is chosen like a part's. When that one gets out of reach, another one starts over.

It notes each finding with the app's `note_finding` tool, so a run that ends early has still told what it found. At the end it writes one message in the chat. With findings it is for the Lead, which gets it in its running turn or in a talk, and puts what matters on the card. When the sandbox refused a program the project needs, the report names it in `needs`, which goes to the Lead with the message. Once the project allows commands outside the sandbox, `newTest` starts one more run, which has `run_host_command` (`letOutside`). The run is only in memory: a restart, or Stop and Resume, starts a new one as long as no card is written. Stop and Remove take effect once the Tester has ended. The app downloads no browser. The Tester uses one when a browser's MCP server is on for the workers.

### 3. The Lead's plan: milestones and parts

A plan (`plan` and `partSpec`, in `contracts.go`) is one milestone with its parts, and those of the next one that begin early. Each part has:

- a goal and requirements;
- `depends_on`;
- one check command and its timeout;
- a model and effort;
- skills and needs;
- its folder and submodules;
- seed folders (ignored folders to copy into the copy, such as build caches);
- `milestone`, when it is one of the next milestone that begins early.

The Lead writes every plan: with the start card, in review, in follow-ups and in repairs. When the customer changes what the project should become, the same turn returns a `roadmap` (`changedRoadmap` in `contracts.go`): new or changed requirements, and every milestone that isn't delivered yet. New work for a finished project is a roadmap that goes on after its last milestone.

A milestone's `goal` in the roadmap says when it is done. The operator sees it on the page, and the review gets it. A plan has 15 parts at most for a milestone (`mostParts`), and one that has more already doesn't grow (`tooLarge`): a milestone that keeps taking in work never ends. That goes for the plans the Lead makes at a start, for the next milestone and in a talk. A repair, a rework and a talk about a part that stopped or work that GitHub refused may go over it (`repairing`). Which milestone a wish goes into is the Lead's to decide (`prompts/lead.md`).

The Lead is one long-lived channel per project, kept in memory (`Engine.lead` in `milestone.go`). `releaseLead` closes it, and a restart opens a fresh one. Every Lead answer uses the `LeadTurn` schema and goes through one step, `applyLead` (`revision.go`). That step applies replies, questions, a plan revision (`lineUp`, then `applyRevision`), a review or `done`.

The project's rules (`internal/project/rules.go`, table `project_rules`) are what the customer decided for all work. They are apart from the project's state, because both the Lead (`rules_added`, `assumptions_dropped`) and the customer (**Rules** tab, `POST /api/project/rule`) change them at any time. Workers and the Reviewer get them with every turn, the Lead with every turn, and the agents at work hear of a change at once (`RulesChanged`). The Lead gets the customer's change as a line of the app's in the chat, and changes the plan when it has to. The Lead keeps them to 12,000 characters together, so that everyone can read them all.

### 4. Running a milestone

`execute` (`milestone.go`) runs after any wait has ended. It calls `executeMilestone`, which:

1. resumes a delivery that was in progress (`bringBack`, then `deliver`);
2. has the Lead judge the operator's uncommitted files (`judgeOperatorChanges`, see below);
3. decides whether the finished parts go online (`prepareMilestoneMode` in `publish.go`);
4. writes the context packet (`contextPacket` in `turns.go`), with the Lead's notes in `Assumptions`, each under an ID (`noteID`) by which the Lead drops it when it no longer holds. It is long: a worker gets its goal, the text of its requirements and the project's rules in its first message, and searches the packet for the rest;
5. runs the parts (`runParts` in `wave.go`).

`runParts` starts every part whose dependencies have finished, combines each one as it finishes, and starts the next, up to the worker limits: the global **Worker limit** and the project's own (`Settings.WorkersAtOnce`). `getInLine` (`places.go`) keeps one line for all projects: a worker starts when it is the first in line whose project has a free place. A changed limit reaches the line at once, through `Store.ProjectAccessChanges`. A planned check or a `run_host_command` that may take longer than two minutes also needs a place in `Local.heavy`, one for every two cores (`room` in `bench/command.go`): such commands use several cores each, and too many at once run each other out of time. The time limit counts from the start, and after 10 minutes of waiting the command starts anyway. The Lead knows how many workers its project can have when it splits work (`workers_at_once`). It says how long a milestone takes from what earlier ones took in all projects (`Store.WorkTimes`, in `times.json` beside the context packet). A `store.Clock` on each worker and milestone adds up the time that really ran, so a stopped project or a closed app doesn't count. A revised plan applies between two of these steps: workers of parts it doesn't keep stop, the others run on, and new parts start at once. For each part, `runPart`:

- makes or resumes the part's copy (`prepareWavePart`, in `part_workspace.go`);
- opens a worker channel with the `WorkerReport` schema and `prompts/worker.md`. When an earlier worker of the part was stopped in that copy, such as by closing the app, a Claude worker goes on with its session (`KeepSession` in `runner/claude_session.go`): Claude Code keeps it under an ID made from the copy's path, and it is deleted with the copy. Any other Claude session keeps nothing: `Close` asks Claude Code to quit, so that it deletes the session's long outputs, before it stops it. Codex and every other role start a new session;
- tells the worker to call the app's `run_check` tool after its last edit.

The tools the worker gets come from the MCP proxy:

- `run_check`;
- `get_finished_work`: its copy starts at what was combined by then, and this brings in what was combined since (`workspace.Update`). The work goes on top as one commit, and `Worktree.Base` moves with it. A conflict leaves the copy as it is, for the combine step to resolve;
- `run_host_command`, where the project allows commands outside the sandbox;
- `post_message` and `read_chat` (`chat.go`);
- `read_history` (`history.go`), which the Lead has too: the latest commits, what one changed, or what differs between two. The app runs that Git command in the operator's repository, whose settings no agent can write (`workspace.History`).

The worker installs the packages it needs itself, inside its copy. A worker turn ends `done` or `blocked`. A part has one turn, and a second one when the Reviewer found something.

#### The bench

The engine never touches a part's folder, its agents' sessions or its commands itself. It asks a `bench.Bench` for them, an interface, so that a part can be worked on at another computer. `bench.Local` is this computer, and `Config.Computers` lists the others, each with its own from `internal/remote` (see "Several computers"). `runPart` and `reviewPart` read as if the folder were here:

- `Folder` makes the folder at the commits a `bench.Job` names, and `Sit` sets it up and gives a `bench.Place`. The `workspace.Worktree` that comes back is the bench's own record: the engine saves it and hands it back, and reads only its text and its base from it. `On` says which computer it is on, and its paths mean nothing on another one (`benchOf`);
- `Place.Open` opens a session for a `bench.Seat`, which names the role, the model and the skills, and has the engine's own app tools (chat, history, `get_finished_work`). The bench adds its own: `run_check`, `run_host_command`, `make_picture`. The access level, the MCP servers, the prompts and the skills are the bench's (`bench.Config`);
- a session is a `runner.Channel`. The bench has its own around the provider's (`session.go`): input for a running turn first sets a command of the app's aside, and a turn has ended once its commands have, too;
- `Checked`, `Update`, `Look`, `Changes`, `PutBack`, `Finished` and `Files` are what else the engine wants from the folder; `HandOver`, `Finish` and `Drop` say what becomes of it.

What goes through the interface is plain data, except the context and the handlers of the engine's tools. The context carries the end of the wait and the steps the activity line shows (`bench.WithSteps`), and a handler gets an agent's files from the bench (`bench.WithFiles`).

The Lead, the Shop, the agent that resolves a conflict and the one that makes a picture always work at `bench.Local` (`Open`, `Conflict`, `Draw`). So does a finished part's check when it has to run again (`Again`), also of a part that was built elsewhere.

### 5. Checks

The worker's own `run_check` result is the only proof, and it holds for the files it ran on (`partReceipt.CheckedOn`). It runs again only when the operator's branch moved meanwhile (see Review and delivery).

`runCheckTool` (`bench/command.go`), which `mcpproxy.Background` runs beside the call until the turn ends, goes through `workspace.Check` (`workspace/work.go`), which:

1. commits the worker's files in its copy;
2. runs the check right there through `checks.Executor.Run` (`internal/checks`), with the copy's build caches;
3. puts the copy back to the commit with `git reset --hard` and `git clean`, in each submodule too. Ignored folders stay.

In the app's own copies Git may save what it compared (`GIT_OPTIONAL_LOCKS=1` in `gitIn`), so it doesn't read and write large files again at every check. In the operator's folders it may not.

The commit is the proof, and it is what gets combined and delivered.

On finish, `runPart` requires a passing result for the commit that holds the finished files (`Place.Checked`). What `get_finished_work` brought in makes an earlier result void, also when it is only in a folder beside the worker's.

**Early parts.** A plan can hold parts of the next milestone, never of a later one. `partSpec.Milestone` has its number, and their rows and threads carry it from the beginning (`partID`), so nothing is renamed when it begins.

- They start only when a worker's place is free at once. A part of the milestone that finds none stops one of them, which goes on in its folder later. No part of the milestone may need one (`validatePlan`), and it waits for none (`canWait`).
- One whose worker can't go on or has no allowance left, or that no computer can do now, rests until its milestone begins, without a note to the Lead. No message ends that: its worker reads what it got when it goes on, and the Lead answers the operator for it (`addressee`). When it has asked the operator something, it waits for that answer instead (`WaitForAnswer`).
- `milestoneDone` counts only the milestone's own parts. When it is true, `runParts` starts nothing more and ends what still runs as **Pause now** does. The job then returns, and the next one reviews and delivers. An app that restarts there goes straight to that.
- One that is ready rests in its folder until its milestone begins, too (`settlePart`). So nothing of the next milestone is ever in a delivery, where it could break what is reviewed, and an early part that builds on another one starts only then.
- The plan for the next milestone revises what was planned of it (`before`): the app keeps all that the Lead doesn't cancel or write anew (`fillKept`), with its folders. Each part gets what the milestone before it brought into its folder, and its check has to pass again (`bringIn`).

A part that can't go on holds up only what builds on it (`partStopped` in `repair.go`): the app writes to the Lead, which has to say in that talk how the part goes on (`settled`): with a reply to its worker, a revised plan, what it waits for, or a question to the operator that names the part. The note is the only record. The part waits while it is pending (`stopped`), also over a restart, and then starts again in its folder. A worker that reports `blocked` waits for something and hasn't failed. When it names another worker in `waits_for`, nobody has to decide anything and the Lead gets no note: the part rests for that worker's part at once, unless the two would wait for each other. When the Lead says nothing about a stopped part and its worker's own question to the operator is open, the part waits for that answer (`WaitForAnswer`). A part that lacks something of another part, or the answer to someone else's question, rests once the Lead has put it in `waiting`: the part's record keeps what it waits for (`store.Part.WaitsFor`) until its status changes, so its worker still hears the answer when the part has to wait for a computer first. It is also kept by itself for its worker's own question, for the Lead's blocking question that names it, and for the access card that it needs: these hold it until they are settled. Otherwise it starts again when that part is finished, the question is settled or any message for its worker comes, so the Lead can't both write to the worker and let the part wait. Its worker is told the answer with its files, and the answers to later questions that held the part too, the newest last, and that they count for more than its assignment and its last report (`came`). `canWait` ends a wait for something that can't come any more, such as a part that itself needs this one. A failed check, a stalled turn, a folder that can't be made ready, a finished part that can't be combined or a Deny on the part's access card is a failure, and what else fails before the Lead has looked belongs to the same one. The third in a row, with no part finished in between (`Failures`), pauses the project (`pauseOnFailure`). So a large milestone can have many, but one where nothing works stops early. The third stop of the same part that the Lead had to look at since the operator last wrote pauses the project too, whatever stopped it (`Store.AppNotesSince`): the Lead and a worker that can't solve something alone would otherwise go in circles without the operator knowing. A part whose worker only waits (`errBlocked`), such as for the Lead's word, doesn't pause anything while another part can go on: from that stop on it rests for the next such part without asking the Lead again, and starts when that one is finished or a message comes.

When the merged check or the delivery fails, the Lead gets a repair turn (`repairWorkFailure`). A part that is saved as finished but isn't on the integration branch yet gets there too, and nothing new starts before. After two such repairs in a milestone (`Repairs`), the next failure pauses the project. So does a used-up turn allowance, which grows with the parts the Lead adds, except for an open failure or its review (`applyRevision`). Resume starts all three counts again.

For a milestone with several parts, the Lead can add an integration part that depends on all the others. Its check runs on the combined code. Otherwise the delivery reports "merged check skipped" (`plan.sinks` in `delivery.go`).

**The Reviewer** (`reviewer.go`) tries a part once its check has passed and before it is combined, while the worker's session is still open. `runPart` calls `reviewPart`, which:

1. opens a session with the `Reviewer` schema and `prompts/reviewer.md` on a model of the cost profile (`openTrying`, which the Tester uses too): another provider's first, then another model of the worker's provider, then the worker's own. `SessionOptions.Exact` keeps the switch at a usage limit from choosing instead. It has the sandbox and the MCP servers of a worker, `read_chat`, and `run_host_command` where the project allows it;
2. gives it the goal, a file with the diff (`workspace.Diff`), the check's result and the worker's chat. After 20 minutes the app asks for its answer with what it has seen by then (`callTime`), and after 30 it ends the look. A look begins with a commit of the worker's folder (`Look`) and ends with that folder put back to it (`PutBack`), as at a check;
3. posts what it finds as "Reviewer → Worker 1" and runs the worker's next turn with it. That turn needs a passing check like the first, and its report's `message` is posted as the answer;
4. lets it look once more, in a new session. What is still open then is posted to the Lead.

What came of it, with what the Reviewer says it really tried, is the part's `partReceipt.Review`, which the Lead's milestone review gets as evidence (`projectState.reviews`) and the operator reads under the finished part in **Plan**. When the Reviewer can't work at all, the chat says so, with the reason, and findings are learning evidence. These messages go to their members in the app's own prompts, so they are posted as handled (`ChatPost.Given`). Each look is a session of its own, so what the Reviewer started ends before the worker goes on. The Reviewer's turns don't count against the milestone's allowance. A Pause starts no look: the finished part counts, and its review says that nobody tried it. When it has no model, fails or runs out of time, the part goes on and the review says so. A `narrow` part and one that changed nothing get no Reviewer.

A Stop ends a look. `finishedBefore` in `parts.go` then takes the part up at its review: the part's thread ends with a check that passed on the commit its folder has, and nobody has written to the worker since (`store.PartReport`). A part the Lead plans anew gets a line in its thread, so its worker starts. The worker's new session gets its part only when the Reviewer finds something.

### 6. Combining parts

`combine` (`parts.go`):

1. puts the part's changes on the folder's integration branch as one commit, with `git merge-tree` and without a copy (`workspace.Combine` in `workspace/combine.go`). Its message is the part's `commit_title`, which the Lead gives in a repository with a form for titles (house skill `commit-titles`), or else its ID and title. A submodule's changes are combined in its own repository;
2. on a conflict, sets up a copy with Git's conflict marks (`PrepareConflict`) and gives a worker a turn to resolve it (`resolveConflicts`).

A part whose check passes without changing a file is finished and has nothing to combine. A milestone in which no part changed anything is reviewed like any other, and the Lead decides whether that was all it was for.

**Packed files.** What the customer gets as a file, such as a packed game, has no place in Git. The worker puts it into `Finished` in its copy, and `giveFiles` copies it into `Finished` in the project folder once the part is combined (`workspace.HandOver` in `finished.go`), in a folder of its own that shows up once it is complete. The chat message has the button that opens it (`Message.Folder`). `PointGit` keeps `Finished` out of Git with a line in the repository's `info/exclude`. A Git repository in there isn't given out, also one without a `.git`, because its settings can start programs. `Manager.Finished` refuses it for every way there, and `run_check` tells the worker while it can still take it out. `partReceipt.Files` lets a milestone that only packs be delivered. The Lead's review lists what is in `Finished` (`workspace.Given`), and its `launch` can open one of those files by its path in the project folder, also one from an earlier milestone. `validateLaunch` refuses one that isn't there and a program for another system (`platform.ProgramFor`).

The parts that build on one with packed files get them too, so that one can pack a program on this computer and another try exactly that on the next. `partReceipt.Files` has their paths in the project folder, and `received` goes through the parts a part depends on, each after those it builds on itself: where one made a file anew that it got from another, the new one counts. A part that was begun early keeps them when its milestone begins and the delivered parts leave the plan (`partSpec.Received`). A check that passed before a stop doesn't count for a part with such files (`finishedBefore`), because Git can't tell whether they are still the same. `Sit` lays them out in `.received` in the copy (`Job.Received`), each time anew, so a part that goes on has what was made last. On this computer that is a copy (`workspace.Receive`), on another one `transfer` brings them. They aren't in the part's own `Finished`, because there the app couldn't tell what the part itself made for the customer from what it only got: nothing in `.received` is committed or given out, and it goes with the copy. What the customer has removed from their folder isn't there.

`finishPart` saves the receipt first. It then moves the integration ref with Git's compare-and-swap (`update-ref new old`, `workspace.Advance`). After a crash, or once a part has to be redone, `syncIntegration` lines the ref up with the finished parts (`lineUp`): they keep the order they were combined in, and where a part between them went, `Combine` puts those after it on the work before it.

### 7. Review and delivery

`prepareDelivery` turns the milestone into one candidate commit per changed folder, or takes the parts' own commits where they have a `commit_title` and the operator signs none (`DeliverAsIs`), with the files the workers checked (`workspace.PrepareDelivery`), and sets up one copy of each for the review. When the milestone has one last part, which builds on all others, that part's check proves it if it ran on exactly these files (`proof`, which compares what the commits hold). Otherwise the review and the delivery say that no check ran on all of it together. A milestone that only tried something changes no folder, and gets them all as they are. Then `deliver` runs these steps:

1. **Review.** `reviewDelivery` asks the Lead to review the candidates (`accept` or `rework`), with the check's result and what the Reviewer said about each part. An accept on a non-final milestone must include the next plan, and a rework a new part or a blocking question, or the same review would come again (`validateReview`). Only an accepting review is saved with the delivery, so what was refused is never delivered, also after a failure right then. Every milestone gets a Lead review.
2. **Catching up.** `catchUp` is the one path for a branch the operator moved while the agents worked. `DeliveryState` asks Git, for each folder, whether the candidate is already delivered or no longer goes on the operator's branch. `workspace.CatchUp` puts a moved folder's work on the branch's newest commit. Then the check of every part of the milestone that no other of its parts builds on runs once more in the part's own copy, moved to those commits (`checkAgain`), with the folders the milestone didn't change as the operator has them now. A part that was built on another computer gets a new copy here for it, and one that only another system can do has no such check: the delivery then says "merged check skipped". A conflict or a failed check restarts the milestone on the new base and goes to the Lead like any failed work (`restart`). Parts that went online as they finished stay as they are and no check runs again: they only join what the operator has (`joinFolders`), and the delivery then names no check.
3. **Rehearsal.** `CheckDelivery` asks Git in every folder, before anything is written, whether the delivery would overwrite something (`git read-tree -m -u -n`, in `workspace/delivery_refusal.go`), and runs `git lfs fsck` when the project uses LFS. In a folder that refuses, `git merge --ff-only` refuses too and names all the files. An ignored file in the way is found only by the delivery itself. It also names write-protected folders that would get something, and the operator is asked for them with an access card (`protected_folders` in `access.go`). After Allow `deliveryIntent.Open` holds their names, and `Delivery.Open` opens them for the moment of the merge. Deny goes to the Lead like any other.
4. **Delivery.** `Deliver` fast-forwards each folder with `git merge --ff-only --no-overwrite-ignore --no-autostash`. Changed submodules go first.
5. **Finish.** `finishDelivery` adopts the delivered commit as the next base (`AdoptDelivery`; when the parts go online, the integration branch just goes on), saves the delivery card, asks the Lead to learn from the milestone and applies the next plan.

A started multi-folder delivery is finished rather than dropped (`deliveryStarted`, read from Git): the project pauses with Git's message and Resume finishes the other folders.

### 8. The operator's uncommitted files

Agents work from commits only. Before each milestone, `judgeOperatorChanges` (`operator_changes.go`) lists the operator's uncommitted changes (`workspace.OperatorChanges`, one `git status` per repository) and asks the Lead with the `OperatorChanges` schema, in a session of its own, because Claude keeps one schema for a whole session:

- real work is committed with the operator's own Git, so their hooks run;
- editor churn is left alone;
- only an unsure case posts one question card.

The same look runs when Git refuses a delivery because of the operator's files (`settleRefusedDelivery`). Real work is committed and the milestone re-applied on top. Leftovers are stashed, delivered around (`deliverAround`) and popped back (`bringBack`). The stash's commit is saved with the delivery, so the next pass after a crash still pops it. Only an unsure case posts the card.

The card lists the files with their state. Its buttons are **Commit**, **Put aside**, **Throw away** and **Leave**. Each runs one Git action (`SaveOperatorChanges` in `workspace/operator_git.go`: `commit`, `stash push`, or `stash push` and `stash drop`), and the delivery then continues by itself. A file's path is its ID everywhere. The card's own ID holds a digest of what its files contain (`FileContents`): "Leave" holds while it stays the same, and "Throw away" does nothing when it changed. Any other refusal from Git goes to the Lead as failed work.

### 9. Online: a merge per finished part

With pushing allowed and an upstream for every folder's checked-out branch, `prepareMilestoneMode` (`publish.go`) lets the milestone's parts go online one by one. The first milestone starts from the fetched upstream, and a later one joins it into the work so far (`milestoneBase`).

`runParts` starts `publish` beside the parts whenever one has finished. Steps that touch the project's state run between two steps of the build (`inTurn`). Projects without a running build publish from the engine's loop while `BranchMode.Left` is set. One pass over a folder (`publishFolder`) repeats these steps until its upstream holds the integration branch's tip:

1. **Look.** `workspace.Publications` fetches the upstream into the object database only, so the operator's remote-tracking refs stay as they are, and compares it, and the app's own branch there, with the tip. Git alone decides what is online. Of pull requests only the milestone in the branch's name is saved.
2. **Tell.** `sayNews` compares the upstream with `refs/agentchat/upstream/<folder>`, the last commit the app told about. The app's own parts are said in the chat, with each one's summary and what the Reviewer said in the details, and commits of others go to the Lead.
3. **Take in.** `takeIn` joins `Publication.Others`, which is the upstream and what others added to the app's own branch, into the integration branch (`workspace.Join`; an agent resolves conflicts) and saves the result as the folder's `Carried` commit. Parts below it stay as they are from then on: they are online or on their way there, so only a new part undoes them. GitHub runs no checks for a commit that one of its jobs added, such as formatted code, so the app always uploads a commit of its own on top. In a submodule's repository, commits added to the app's branch aren't taken in.
4. **Merge.** `mergeOnline` brings the tip into the upstream, submodules first. The tip has all that is in there after the step before, so a plain push moves the upstream forward to it (`workspace.Merge`), on any host. A submodule's upstream can have commits of others that the project doesn't use: those are joined first, as a pull request's merge does it, and the project goes on recording its own commit. The same goes for the operator's own merge of the app's branch, which has no new files. When somebody else was faster, the pass looks again. When the push is refused, such as to a protected branch, the tip goes to the app's own branch, `slop-machine/milestone-<n>-<id>`, and the operator reads once what they can do. That branch keeps its name until all that went there is merged (`BranchMode.Branch`), also when the next milestone begins meanwhile: its parts go there too, and so does what others added to it. A submodule's branch is named after the milestone being built, because nothing more can go to one that others added to.

On GitHub, `githubpr.Bring` does the fourth step through a pull request. It pushes the tip to the app's branch, opens the pull request or finds the one that is open, reads the checks of the commit, and merges exactly that commit (`expectedHeadSha`). While GitHub's checks run on what is there already (`Publication.Pushed`), newer parts wait for the next pull request. The merge commit's text leaves out the pull request's title, because some release tools would read it as a second change. Without the sign-in, or in a repository that it doesn't reach (`Held.Unreachable`), the push into the upstream does it as on other hosts, and the chat says once how to get pull requests.

A failure is a `notOnline`: its text is posted once per milestone (failed checks once per commit, because the next one can be the repair), to the Lead when an agent can fix it. The Lead's answer to that needs a reply to the operator, a question or a plan (`askLead`): the app can't have failed checks run again, so nobody else would say why the work waits. One that may pass by itself, such as a connection that failed (`passing`), is posted only when the next pass fails that way too (`offline`). A `notOnline` with a `wait` is no failure and isn't posted: GitHub's checks still run, or the work waits beside a branch that the app may not push to. The pass runs again after ten minutes, or after one while checks run, also while the next milestone waits to begin. It asks the operator for a permission only when GitHub said that one is missing (`githubpr.ErrNotAllowed`). The page tells the app when the operator comes back to it (`POST /api/returned`), and `LookOnline` then has every project with work left look at once, because they may just have allowed or merged it there. It never holds up the parts or the delivery.

The delivery of such a milestone (`DeliverAsIs`) brings the integration branch's own commits into the operator's folder, not one new commit, so the folder and the upstream have the same history. `joinFolders` joins commits that the operator made meanwhile. `UpdateFolder` (`folder.go`, `POST /api/project/folder`) does the same during a milestone, up to `Carried`. Both ask `platform.ProgramsWriting` (`lsof`) which programs hold files in the folders open for writing: the button names them before it changes anything, and the delivery, which mustn't wait for a forgotten window, names them in its message.

`whereWorkIs` adds to each Lead turn, from Git, which finished parts aren't merged and which the operator's folder lacks, and why the last pass couldn't merge them (`BranchMode.Why`, for each folder the text of its `notOnline`). So the Lead also reviews a milestone knowing that. The page gets the same as `Project.notOnline` (`noteFolders`), and the latest delivery card shows it, until the upstream has every change up to the folder's `Anchor`, where the last delivery is. The app's own merges don't count, and neither do newer parts on their way.

`githubpr.Client` calls the tools of GitHub's MCP server (`list_pull_requests`, `create_pull_request`, `merge_pull_request`, `pull_request_read`) with the app's GitHub App token from the MCP device sign-in (`server/github_pull_requests.go`). Agents never see that token, and through the app's proxy they get only that server's read-only tools. The server shows the checks of a commit one by one, without the required ones that haven't begun and without what a failed one found. So for these two the client asks GitHub's API itself, with the same token (`statusCheckRollup`).

### 10. Publishing a version

A version is a tag on the remote, which works with every Git host, and what a repository does with a new tag is its own matter. `internal/release` is all of it. The Lead calls `publish_version` (`Desk.Tool`). Without a version the tool says what the latest ones are and what is new since (`workspace.Versions`), and it refuses in plain words what can't go out: a name that is taken or not in the form of the others, or finished work that isn't merged yet. Otherwise `MakeTag` writes the tag object, with the Lead's notes, for the upstream's commit, without a ref, and a question card of kind `publishVersion` holds it (`Store.AskToPublish`). A press goes to the card and is no message (`answerCall`).

The engine calls `Desk.Look` each time it wakes. It takes every card with a yes whose result isn't in the chat (`Store.Publishing`), so nothing else is saved, and a press counts after a restart too: Git pushes the same object again as "up to date". `PushTag` pushes only the tag, with the operator's own Git. On GitHub the Desk then reads the checks of the commit (`githubpr.Checks`), where the runs that a tag starts show too, a minute after the push and every minute until none runs any more. After about two hours it stops looking and says that. The result goes to the Lead as the app's message (`Store.Published`), with what failed in its detail, and the Lead has to answer the customer or plan the repair (`askLead`). What isn't GitHub's says only that the version is online.

### 11. Learning

What agents learn goes into the skill library, for every project, and only through the Lead's `save_skill` tool (`skillTool` in `learning.go`). It writes a new skill, gives an existing one a new text, or takes one out of use, and posts the Lead's sentence about it in the chat. Skills published by others keep their text. The Lead uses it in three places:

- in a talk, when the customer gives a tip that holds for other projects or asks in their own words to learn something, and when a worker writes that a way of working has worked;
- while planning, when a part needs a way of working that no skill describes;
- in a `/learn` turn, which the customer can start with a link, a file, a folder or in words. After each milestone `learnFrom` posts that command itself, with the parts' summaries, failed checks, findings and corrections folded in its detail. A milestone of small edits that all went well is skipped. The house skill `learn` says what is worth keeping; without it in the library the app doesn't learn.

The library is tidied when the app starts and when the Lead saves a skill (`tidy` in `library.go`): a learned skill that nobody has used for `unusedFor` (30 days) is archived. A skill's note counts its uses, and the note's date says when the skill was last saved, used or restored. A use is an agent's session that was given the skill, for its role or picked for its work (`addSkillContext`). What the Lead opens in the library itself doesn't count. Merging skills on the same subject is the Lead's work, with `out_of_use`.

A `/learn` turn runs like `/status`, beside the work (`answerOnce` in `one_answer.go`). So does `/approved`, with `read_chat` and `send_collection`: the message with the files is its answer.

## State and ownership

### Who owns what

| Where | What |
| --- | --- |
| Store (`internal/store`) | Projects, channels, the event log (`events`), messages and cards, inbox, settings, attachments (their content only until an agent gets them, see Files), MCP server definitions, the browser session, and each project's `projectState` as one JSON blob in `project_states`. The UI read models (`project_milestones`, `project_parts`, `project_members`, project status columns) are views the engine writes. |
| `projectState` (`engine.go`) | The engine's only record of a project's work: request, brief, roadmap, current plan, completed part receipts, live attempts, the delivery in progress, branch history, members (folders), controls and the one `Wait`. |
| Git | Everything Git already knows. Whether a milestone is delivered, whether a branch moved, which copies exist (its worktree list), the integration tip, and saved work (archive refs). The app reads these from Git instead of storing them. |
| Files on disk | The work itself, in the operator's folders and committed to their local Git, plus the app's copies and packets under the data folder. The store keeps only references to them. The skill library is only on disk; everything else names a skill by its name. |

### The one Wait

Apart from Stop and Pause (`projectState.Control`), a project waits on one thing: `projectState.Wait`, an `operatorWait`. Its kinds are the constants of `holdKind`:

- `access`: a project setting the operator must allow;
- `personal-skill`: one of the operator's own skills, for the library;
- `operator-changes`: files the operator chose to leave where the delivery goes;
- `paused`: a failure, a provider limit or a full disk. Resume retries.

`parked()` is derived from Stop or Pause, the Wait, or an open card that holds all the work that is left. It is never stored. A pause of a running build, by the operator or the third failure in a row, also turns on its `pauseSwitch` (`controls.go`): no part starts and no agent gets another turn until the build applies what ends the pause, so whoever is still at work then keeps nobody waiting. `Payload.Until` wakes a wait by itself, for example at a provider reset. The start card, Lead questions and the operator-changes question live in their store cards, which are their only record. A blocking question or access card that names parts holds only those (`heldParts` in `questions.go`). There is one access card at a time: a part with the same need joins it (`Payload.Parts`), and one with another need waits (`Payload.Later`) and asks once it is answered. A card without parts holds the whole project (`onHold`), also after the third failure in a row. A setting turned on in the project's settings settles the card, in a running build too. When a new plan has none of the parts an access card is for, the card closes (`dropCard`).

### Restart recovery

There is no journal to replay. On start:

- `Run` resets worker presence;
- `reconcileCleanup` runs (see Worker copies);
- the loop wakes once.

Each project then carries on from its saved state:

- pending operator messages are still pending;
- a project whose start card was never posted gets it written again (`prepareStart`);
- a part's copy keeps the commits its worker already made, and the next attempt continues there. A check the app was stopped in is undone first (`UndoCheck`);
- `syncIntegration` re-aligns integration refs with the saved receipts;
- a delivery in progress resumes, and Git says which folders already have it;
- put-aside files are popped back first.

Lead and worker channels don't survive a restart. They reopen fresh.

### Backups

`backup.Daily` makes a backup once a day in the folder from the settings, without stopping anything. Another folder ends the one that is being made. `backup.Take` takes a picture of one moment into `backup/now`: a copy of the database, and for each of a project's folders its refs, with the last commit in each worker's copy (`workspace.Picture`). A ref that moved while the database was copied would make the two tell different stories, so `Take` reads the refs before and after and tries again until nothing moved. The objects need no picture: Git only adds them, so they are copied afterwards from the operator's own repositories, with those of Git LFS. When Git tidied up during that, it is all done once more. A repository that borrows objects from another one, or has part of them only online, can't be copied by itself. It is left out, as one that can't be reached is, and the page says so.

`backup.Keeper` has restic keep them: each has everything, what didn't change is there once, and an interrupted one harms no other. A new backup is tagged `making` until it is whole and a seventh of all kept data was read back. Only then do older ones go, seven days each of the complete ones and of those without some project, and only this installation's (`Backup.ID`), because several can share a folder. The place for backups is made only after the folder was chosen (`Backup.New`). Later a missing one means that a disk isn't connected, and a backup must not end up in the empty folder where it was.

`App.Restore` is the way back, on an installation without projects: it makes each repository in a new folder, and `store.Relocate` puts the new paths in the app's own data, never in the chat. All but the repositories comes to `backup-coming` in the data folder, with a list of the project folders that were made. When nothing is missing any more, that folder gets the name `backup-arrived`, and the app starts itself again. `backup.Settle` runs at each start before the database is opened: it puts what has arrived in the place of the new installation's data, or removes what is left of a restore that was cut off, with its project folders. `backup.Beginning` does this for the page, which asks each second how far it is.

A folder that wasn't in the backup stays empty, and a Shop message says where it is, so the operator can put the files there. The database that comes back has `Settings.FromBackup`. While that is set, `main` doesn't start the project engine, and the page shows only **Go on here**, which clears it. After that the app goes on as after a restart. What a backup can't have ends where it does without one: a missing worker copy or another computer's is made again from the last saved commit, a session starts fresh, the programs that tasks had needed are installed again before any agent works (`tools.InstallAll`), and a server that was signed in says that it isn't.

### The app reads only what it writes

- `store.Open` creates a new database at `schemaVersion` and refuses a database at any other version, with one error that names the file (`store.create`). There are no migrations. Everything that belongs to a project refers to it with `ON DELETE CASCADE`, so removing the project deletes it.
- Nothing reads older layouts of state, waits or copies.

## Worker copies

Every part works in its own copy under `worktrees/`. The code is in `workspace/worktree.go`, `work.go` and `copies.go`.

- **A copy is a `git worktree`** of the operator's repository, at a commit and on no branch (`PrepareFolders`). Git lists the copies, keeps their commits safe from `git gc`, and gives them the repository's settings and LFS files. They hold no branch, so the operator can switch to any of theirs.
- **Folders added and removed.** The settings change the store's list, while no milestone runs. A removed folder leaves the project's saved state at once (`FolderRemoved`), so nothing is uploaded from it or put back in it any more. An added one is attached with the next work (`syncMembers`).
- **Folders side by side.** All folders of a project come along in one folder, `worktree-<random>/`, laid out as the operator has them (`CompositeLayout`), so a relative path from one to another works. The part changes the first; the others are read-only (`Worktree.Siblings`).
- **Submodules.** A part gets only the submodules it needs, each a worktree of the submodule's own repository (`MaterializeSubmodules`). In one the part may only read, `Commit` puts back what changed (`putBack`), because its worker may not write there: new files go without a word, as programs leave such files behind, and of a changed file the worker hears once. Each changed submodule repository holds a pin, `refs/agentchat/submodules/<id>`, for the commit the parent records (`submodule_pins.go`). Nested submodules are not supported.
- **A part listed again.** When a new plan lists an unfinished part again under its ID, the part goes on with its work (`applyRevision`). It stays in its copy, also when the plan changes which of the submodules there it may write in (`Worktree.Allow`). With other submodules it gets a new copy, which begins with everything from the old one that Git keeps (`Bench.Save`), as when a part moves to another computer (`prepareWavePart`). When something there can't be committed, the Lead hears of it, and the old copy stays. A submodule it could write in before stays so in the plan, since its work may have changes there. When the parts it builds on are others now, or its milestone has begun since, the app calls `get_finished_work` before its worker begins (`bringIn`). A new ID, or another folder of the project, starts afresh.
- **Git LFS.** After checkout, `git lfs dedup` turns the large files into copy-on-write clones of the operator's LFS store where the disk supports it.
- **Ignored folders.** The project's warm folders and a part's seed folders are copied from the operator's folder into the copy, with copy-on-write where the disk supports it (`clone_*.go`). A computer that helps another one has no such folder of the operator's. There the ones of work that ended well (`Finish`) move to the project's folder of that computer for the next work, one step each, and the newest wins (`bench/warm.go`, `KeepWarm`). Copying from there and replacing take turns, for each project (`warmTurn`). Work that was stopped or failed leaves nothing.
- **Cleanup.** A finished part's copy goes at once (`finishPart`), except that of a part no other part depends on in a milestone that is delivered as a whole: its check may run there again right before the delivery (`checkedAgain`). Parts that go online as they finish (**Upload finished work**) keep none. The copy a merge conflict was resolved in goes with the resolution, and a new plan's `applyRevision` lists the copies it has no use for (`projectState.left`), which `runParts` removes once their workers have stopped. The work doesn't wait while such a copy is deleted (`dropCopy`); a large one takes many seconds. What is still left, such as after a crash, `flushCleanup` removes when none of the project's parts runs. Git doesn't list the copies on other computers, so when a plan changes while no part runs, they go right after it is saved (`dropElsewhere`). A worker's unsaved work is first saved on an archive ref, `refs/agentchat/archives/<project>/<copy>`, in the operator's repository and in each submodule's. The file `.agentchat-work` beside a copy says that it holds work, until the work is combined (`Finish`). Then the folder moves out of the way in one step and `git worktree remove` takes it off Git's list. A project's package cache goes with its last copy. Its servers keep theirs until the project is removed, because the Lead's can be running.
- **The startup sweep.** At engine start and after a clean stop, `reconcileCleanup` runs `flushCleanup` for every project and then `CleanLeftovers`. That removes everything else under `worktrees/`, such as copies of removed projects, which are archived the same way: `.agentchat-work` names their repositories. A copy whose repository Git can't reach stays, and the log names it. `checkscratch.Owner` removes the leftover `/tmp/ac-<hash>-*` folders. The sweep never touches the operator's files, worktrees or branches.

## Sandboxing

### CLI sandboxes

- **Codex workers** run with `workspaceWrite`. They can write only to the copy and the turn's private home and tmp. Network is on for workers, and `/tmp` and `$TMPDIR` are excluded (`runner/codex.go`). Codex would trust a worktree of a repository the operator trusts and load `.codex/config.toml` from it, which an agent can change, so the app opens each copy as untrusted.
- **Codex leads and replies** are `readOnly`.
- **Claude workers** get Claude Code's own sandbox (`runner/claude.go`):
  - `failIfUnavailable`, with unsandboxed commands off;
  - writes allowed only in the turn's private folders, of which its file tools open `$TMPDIR`, where its commands leave pictures (`--add-dir`);
  - `denyWrite` on `.git`, `.claude`, the operator's Git data (`SessionOptions.GitData`) and the read-only roots;
  - `allowLocalBinding`, so a server they start can listen on localhost, where a browser's MCP server reaches it. Codex allows that with the network;
  - Edit rules limited to the copy.
- **Claude leads** get only `Read`, `Glob` and `Grep` in the project's folders, except its `.env` files, plus web search and the app's MCP connection when those are on. They get no shell.

What a worker leaves running ends with its session at the latest. A command of Claude's ends its own process group (`endLeftovers` in `claude_shell_scratch.go`), and Claude's background tasks end with Claude. For Codex, `session.Close` sends `thread/backgroundTerminals/clean`, and `thread/unsubscribe` so that Codex lets go of the folder. A helper that the agent started has a thread of its own, which Codex neither ends nor closes with the agent's. So the session notes them from the notifications (`session.helpers`), and `Close` ends them the same way. A program that starts a session of its own isn't covered there: it ends before its copy goes. `dropSet` has `platform.EndPrograms` end every program that runs in the copy or whose command names something in it, but only when what started it has ended: so no agent at work, and nothing from a terminal of the operator's.

Both CLIs start without the operator's local settings:

- Codex runs `app-server` with plugins, hooks, apps and memories off, and without the user's own `notify` program, which would run after every agent's turn. Each thread's settings turn off its list of the skills on the computer and its bundled skills.
- Claude runs with `--restricted --setting-sources "" --strict-mcp-config --disable-slash-commands --permission-mode dontAsk` and auto memory off.

### Checks

Checks run through `codex sandbox` with a permission profile written for each run (`internal/checks`). The profile:

- lets the run read the computer except the home folder, apart from the toolchains `PATH` runs from there, Codex itself, which starts once more inside its sandbox on Linux, and the operator's Git data for its copy, which package managers and version scripts read (`Worktree.GitData`);
- lets it write only its copy, its scratch folder, its TMPDIR and the project's package cache.

A link in the home folder gets no rule: what it leads to is judged by its own place, and on Linux Codex's sandbox (`bubblewrap`) doesn't start with a rule for a link.

On Windows that profile would need an administrator's setup of Codex's sandbox, so these runs get the write fence instead (see below) and can read the home folder.

Each run gets a private home unless the project's access level is High or Full. The level (`store.Access`: Low, Medium, High, Full) is one setting, and each includes the one before. Every command and check takes it as it is when it starts (`currentAccess`), so an Allow counts for the agents that are already at work. An agent's own sandboxed shell keeps the home its session began with. The run's environment is that home, its TMPDIR, the cache variables, and the operator's `PATH` and locale. As in the agents' own commands, Git settings in it make a push to a server fail (`checkscratch.Env`).

### Outside the sandbox

From the access level Medium on, and at every level on Windows, where Claude Code has no sandbox and Codex's can't be used for checks (`Access.Programs`):

- checks run on the host;
- workers of both providers get the app's `run_host_command` tool (`bench/command.go`). Codex workers keep their sandboxed shell beside it. Claude workers get no `Bash`, so there is one way out of the sandbox and it works the same on every OS. The Tester and the Reviewer get the tool too and keep their sandboxed shell, which a server they look at has to keep running in. On Windows no agent in a copy has a shell of its CLI.

A worker's command uses the turn's own home and TMPDIR and the project's package cache, so its next commands find the files. Every outside command is authorized again against the project's current settings just before it runs.

### Programs the app installs

A part names a program the computer doesn't have in `access_needs`, with access `program`. The Lead finds the name with its `find_programs` tool, and `validatePrograms` refuses a plan with one the app can't install. The start card lists them, and Start is the yes to exactly those; a later milestone asks on one access card for all of its parts (`programs`). `runPart` installs them just before the worker starts, on the computer that has the part's folder (`Bench.Install`). A worker that finds one missing during its work reports `blocked` with the name in `program`, which `validateReport` checks the same way. One that needs a connector does so with access `mcp` and its name in `server`: its first input lists those it doesn't have (`connectorsOff`), because they are off, or because they don't start on its computer. For the choice of a computer one that is off counts like one that is on (`ownRules`), because `partAccess` asks for it before the part starts there. One that is off is asked for with the card, and one that is only missing on that computer takes the part to another one (`notThere`), also right after the yes (`runPart`). Either becomes a need of the part in the plan (`alsoNeeds`), and the part starts again in its folder: that asks with the card if there is no yes yet, and installs it, on every computer alike. A Lead that revises the plan meanwhile doesn't lose it (`applyRevision`). **Deny** takes the card's programs off all parts (`settleAccess`), so that the next card doesn't ask for them again. When the part has that need already, installing it didn't help, and the part goes the way of a failed installation. A failed installation goes to the Lead like a failed part, and on another computer it sends the part elsewhere (`notThere`). `prepareDelivery` installs the milestone's programs on the main computer as well, because checks can run again and the result is opened there.

`internal/tools` has mise do it. The app downloads the pinned release, checked against its checksum, when the first program is asked about. mise runs behind the write fence, with only `tools/` to write to while it installs something and otherwise only a temporary folder of its own there. It sees none of the operator's own settings, and takes only names from its own list, from sources with ready-made, checksummed programs. `allowed/programs.json` keeps the yes, which counts for every project and computer, and the version: `Exact` takes the one that is on the main computer, or the newest when a program is first needed, and from then on all computers get that one. It lies beside `tools/`, so that a backup takes it along and nothing that mise installs can add to it.

The installed programs come first on the app's own `PATH`, and every session, command and check that starts afterwards gets it from there. Checks in the sandbox can read `tools/`.

### The write fence

At the access level Full there is no fence: some programs only work with a helper that is already running, and Windows refuses that connection to a process of low integrity or of another account. Every other command outside the sandbox starts through `fence.Apply` (`internal/fence`), called in `checks.launch` for agents' commands and in `internal/tools` for mise and for asking a program its version. The operating system then refuses writes outside the folders the run was given, for the command and everything it starts:

- **macOS**: Seatbelt, through `sandbox-exec` with a profile that allows everything but writing. It also refuses Apple events, opening apps, changing settings and signals to other programs, because each makes something outside the fence act.
- **Linux**: Landlock. The app starts its own binary with `--slop-machine-internal-fence`, which limits itself and then becomes the command. It needs ABI 3 (Linux 6.2). Where the kernel has less, `enclose` has bubblewrap start the command, with everything but the run's folders, `/dev` and `/tmp` mounted read-only and with processes of its own. It isn't the one way for every Linux, because Landlock also works in containers and under Ubuntu's AppArmor rules, keeps what was in `/tmp`, and lets `ssh` read its system-wide settings, whose owner a user namespace doesn't know.
- **Windows**: a token at low integrity, and a low label on the run's folders. The label stays on the files, also when their folder moves, and Windows starts a program with a low label at low integrity, whoever starts it. So `internal/tools` takes it off `tools/` again (`fence.Close`) when an installation has ended, and a warm folder is copied beside the copy into a folder that has it already (`fence.Share`), because the copy gets it with its first command and passes it on only to what is made inside. Nothing moves from a copy into the operator's folders: `HandOver` copies, and Git writes the rest. A warm folder that a helping computer keeps does move (`KeepWarm`) and stays low on purpose: package managers link its files from the project's package cache, which has the same label then.

Without a working fence the command doesn't start. There is no fallback, no list of forbidden commands and no exception for a program: don't add one. Only the operator turns the fence off, for a whole project.

The shared `/tmp` stays open for adding files, because tools such as Unity and .NET use fixed names there. macOS refuses to remove what was there when the command started, except a socket nobody listens on, which a tool must remove to start again. It also refuses to remove or move the run's folders themselves, and `fence.Folder` refuses one that has become a link: either would open another folder to the next run. Landlock can't tell old from new, so on Linux nothing in `/tmp` can be removed. With bubblewrap everything there can: mounting each thing on itself, so that it stays, takes seconds per command when there are a thousand, and doesn't keep what is inside a folder.

The operator's cache folder is open too (`checks.launch`): programs such as Unity's editor log errors, which fail their own tests, when they can't keep their caches.

.NET builds share a compiler server, found by a fixed name in `/tmp`. Started inside a fence it would serve other copies and the operator's own builds, and be refused their files. So checks and commands get `UseSharedCompilation=false` and `MSBUILDDISABLENODEREUSE=1`. Unity asks for the server whatever those say, so on macOS the fence refuses that server's locks in .NET's `global` folders in `/tmp`, and the compiler then works alone. The locks of other .NET programs are allowed: the licence service of Unity's editor doesn't start without one.

The fence covers what the app starts itself. Codex's own shell runs in Codex's sandbox, which on Windows doesn't stop deletes outside the copy. So there every agent in a copy of the project has only `run_host_command` (`shell_tool` off in `Codex.Open`), also the one that resolves a merge conflict. Read-only agents and the one that makes a picture in a folder of its own keep Codex's shell. "Commands outside the sandbox" in `docs/safety.md` lists what else the fence doesn't cover.

`platform.Group` ends a command together with everything it started: a process group on macOS and Linux, a job object on Windows. A program that starts a session of its own leaves the group on macOS and Linux; it stays behind the fence, and ends with the copy it works in (`EndPrograms`).

On Windows the app's own binary is also the shell (`internal/shell`), through the interpreter of `mvdan.cc/sh`. The shell Git for Windows brings can't start at low integrity. It is a POSIX shell there too, so paths are written with `/`; the tool texts and the plan schema say so. Simple commands such as `rm` and `mkdir` are part of it. For those with options that its own lack, and for `sort`, it takes the tools that come with Git (`full`). Its `mktemp` takes a template's folder only by itself, so `inItsFolder` splits the two. Those read the command line of another program a second time, so `unix` starts them with every argument quoted for that. Paths such as `/c/folder` work for a program, a redirect and with `cd`. Scripts add to PATH with colons, as in `PATH="/c/tools:$PATH"`, which would spoil a list that has semicolons. The shell puts it right before it looks for a program (`found`).

### Git in a copy

Only the app runs `git`, and no agent runs `gh`. The prompts and the `run_host_command` tool say so, and the operating system backs it: Git's data for a copy is in the operator's repository, in `.git/worktrees/<name>`, and no agent's command can write there. Claude refuses an agent's `git` and `gh` commands (`Bash` deny rules), its sandbox denies writing that data by name, and Codex's sandbox, the check sandbox and the write fence allow writing only in the copy. In the copy, `.git` is a one-line file that names it. It is there for build tools that ask Git for a version, so reading works, while a commit, a stash, a moved branch or a changed setting is refused.

A command can still replace that file with a repository of its own, whose settings could name programs. The app's Git doesn't read it (`Manager.gitIn`), but the agents' CLIs look at Git in the copy themselves, outside any fence: Codex runs `git status` as a turn starts. So the app writes the file again, in the copy and in each submodule in it, before every turn and after every command outside the sandbox (`PointGit`). It also makes a submodule's folder again that a command has removed, so that Git can bring its files back, at the latest with the next commit: a submodule with nothing in it is never the work of an agent. A tool can also make a second repository inside a copy, whose files Git would not commit. Workers are told to set such tools up without Git, and `run_check` refuses a copy that holds one and says so (`Commit`), so the worker puts it right in the same turn. When a copy is cleaned up, the files of such a repository aren't saved.

When you add code that works in a copy:

- Run Git through `gitIn`. Where Git would look into a submodule, pass `--ignore-submodules`: it would use the `.git` there.
- Write through `copyPath` or an `os.Root` of the copy, and delete through `checkscratch.RemoveAll`. None follows a link out of the folder.
- Don't trust that a submodule's folder is one: `Manager.intact` says whether a command put a link there.

A program that detached itself from its command can still change the copy during these steps. The deletes and copies are safe from that; a CLI's own Git isn't.

Git in a copy still follows the operator's settings, such as filters and signing. A filter that names a script in the project runs the copy's version of it, outside the fence. It runs no hooks and no file watcher, because settings such as `core.hooksPath = .husky` name programs inside the project (`ownPrograms`).

### Per-run TMPDIR

Every check run and every writable agent turn gets its own folder under `/tmp/ac-<owner>…` (`checkscratch.NewTemp`). The path is kept short so Unix socket paths fit. For an agent turn it holds `home/` and `tmp/` (`runner/scratch.go`).

Tools can leave many gigabytes there, which take the disk up to a minute to delete. So the files move aside in one step and are deleted beside the work: a turn's end, the next turn, and the app's start and end wait 200 ms for that at most. What is left when the app ends goes at its next start. On Windows, a folder with an open file can't move and is deleted where it is. Until the files are gone, `Deleting` says so, and work that lacks space waits for that before its project pauses.

How each provider gets it:

- Codex gets it through `shell_environment_policy`;
- Claude gets it through `CLAUDE_ENV_FILE`.

The folder is emptied after each turn and removed with the channel. What package managers download goes to the project's package cache instead, which the worker's check uses too.

## Providers and the runner

`providerRuntime` (`cmd/slop-machine/providers.go`, `provider_cost.go`) is the one `Runner` the engine sees. On each `Open` it resolves the provider and model, and `runner.Routed` has the session ask before each turn whether that choice still holds. It opens:

- a **Codex** thread on one long-running `codex app-server --listen stdio://` process (JSON-RPC in `runner/wire.go`: `thread/start`, `turn/start`, steering and interrupts);
- or a **Claude** `claude -p --input-format stream-json --output-format stream-json` process per channel (`runner/claude.go`, `claude_stream.go`).

A `Turn` streams activity, the final answer and exactly one end event, with an outcome: completed, interrupted, stalled, limited, failed or disconnected. A turn that sends nothing for the stall window is interrupted (`stall.go`).

### Schemas

The structured answers use the JSON schemas in `contract/schemas` (`Intake`, `LeadTurn`, `WorkerReport`, `OperatorChanges`, `Answer`, `Tester`, `Reviewer`, `Ready`), embedded by `embed.go` and loaded in `project.New`. Codex receives the schema as `outputSchema` and Claude as `--json-schema`.

The engine validates the relationships between fields itself, and `askValid` sends the reason back when it rejects a result. Small models often say at once that they can't work, or that something isn't there. A worker's `blocked` and every `Ready` answer are refused once when the agent hasn't done anything yet (`bench.Untried`). A question in the chat counts as something. Where two fields could contradict each other, only one decides: `status` says whether a worker can go on, `summary` why not, and `blocker` only what the app can do about it. To change a contract, change its schema, its Go type and its prompt in `prompts/` together (see `contract/schemas/README.md`).

### Cost profiles

There are three profiles: Budget, Balanced and All-in. Each says how much the agents put into the work. The operator sets for each the allowed models, the most effort for parts, the Lead model and effort, and the small-edit model, and all three can have the same.

- `internal/costprofile` applies a profile, with the operator's choices, to the models the CLIs offer now (`New`). `Policy.Check` is the one rule for whether a model may run at an effort: the engine asks it about a plan (`validatePlanCost`), and `provider_cost.go` when a turn starts.
- Whoever plans, builds or tries something out is told what the profile wants (`Policy.Told`, added in `bench.openSession`), and planning turns how to choose models and efforts by it (`Policy.Choosing`). After a change of the profile the Lead's next turn opens a new session. A worker hears of it when its next session opens, usually with its next part.
- The CLIs report the models and their efforts. All the app knows about models itself is which families are small (`smallFamilies`), which do the small edits, and that Budget has these and Claude's `sonnet` by default. Claude's models are the names that always mean the newest of a line, such as `opus`.
- Planning turns get the allowed models with the remaining usage as guidance (`Policy.Guidance`), and pick each part's model by fit.
- No provider is a default or a fallback.
- An automatic Lead never runs on a small model, on any profile. Among the models that fit, the provider with the most usage left gets the turn, with the first of its own in the order that its CLI lists them. Codex sorts them by priority, and Claude Code begins with the one it recommends (`Policy.Leads`). When nobody knows the usage, a draw by project decides between the providers, never between one provider's models.

### Usage and reserves

- **Codex usage** comes from the app-server's `account/rateLimits/read`. The model list comes from `model/list`, and the sign-in state from `account/read`.
- **Claude usage** comes from Claude Code's `get_usage` control request. The models and the sign-in state come from its answer to `initialize`. `Claude.Account` sends both to a short-lived process, without a model turn.
- `provider_accounts.go` reads both CLIs' answers. `providerRuntime.monitor` asks again every minute, and `ProviderReset` when a provider hits a limit.
- A CLI that is missing or doesn't pass its startup check is tried again every minute (`provider.begin`), so nothing has to be restarted after an installation, unless it is in a folder that the app's `PATH` lacks. While no agent can work, because Codex with its sandbox isn't installed, no CLI works or nobody is signed in, `noAgents` says so with what to type. The engine begins once that is over for the first time (`ready`), so what waits doesn't fail meanwhile. On Linux each look also asks for the packages that the CLI's sandbox needs (`runner.SandboxLacks`), and the provider's note names a missing one. It is worked out anew each time, the page has it with the settings, `resolve` refuses every session with it, and another computer gives no work here.
- A reading counts for five minutes, and until one of its windows resets. After that the usage is unknown and shown as last seen. Offline, Claude Code repeats its last reading, so the reading's own time counts.

At or below a provider's reserve, `usable` refuses new worker turns on that provider. The reserve never stops the Lead. A used-up account gets no new turn at all.

A worker that hits a limit runs again on the other provider when **Switch workers on limit** is on (`switchProvider`). Otherwise, or when both are out, the project waits until the first reported reset (`provider_wait.go`), or until the usage of one is back earlier, such as after a change of plan (`wakeEarly`, every minute).

Image generation is a Codex-only capability (`runner/codex_image.go`), and only one of the ways to a picture: how it is made is the agent's choice, also in a part with `image: true`, and the house skill `make-pictures` says what each way is good for. A Codex worker can generate in its own session. When the project may use a Codex model (`canDraw`), the Lead and the other workers get the app's `make_picture` (`bench/picture.go`). `Draw` opens an image worker, with instructions of its own (`prompts/picture.md`), in a temporary folder with copies of the reference pictures. That one generates or draws with code, and the tool saves the result in the folder of the agent that asked. What the runner saw being generated counts also when the report doesn't list it. The image worker takes no worker place, because the agent that waits for it holds one.

## Skills

- **The library.** `internal/skills` keeps each skill as one folder, `skills/<name>/`, and the name is its only identity. `.agentchat.json` in the folder says where the current files came from and whether the skill is archived. A new skill with an existing name replaces the folder. `go.yaml.in/yaml` reads the header of `SKILL.md`.
- **Built-in skills** are embedded from `seed/skills` (`seed/PROVENANCE.md`) and written at every start, so they follow the build. One that an upload, a copy or an agent replaced stays as it is. Agents never edit the pstack skills (MIT, pinned to one commit).
- **Uploads** are a zip, a folder or a single `SKILL.md`.
- **Local skills.** **Scan this computer** copies from `~/.agents/skills`, `~/.codex/skills`, `~/.claude/skills` and plugin folders (`local.go`). When a name is in more than one, the first folder wins.
- **Personal skills.** When a plan names one of the operator's own skills, its parts wait (`personal-skill`) for **Allow**, which copies the skill, or **Deny**, which takes it off the parts (`project/skills.go`).

### How skills reach the providers

Neither CLI loads skills by itself: Claude Code starts with `--restricted` and `--disable-slash-commands`, and every Codex thread with `skills.include_instructions` and `skills.bundled.enabled` off (`runner/codex.go`). `addSkillContext` (`bench/open.go`) adds the skills to a turn's instructions:

- The Lead chooses skills for others, so it gets the name and description of every active skill.
- A worker gets the paths of the skills picked for its part, with the instruction to read and follow them.
- Each role has skills it opens when they apply (`roleSkills`). `web-pictures` tells workers, the Reviewer and the Tester which browser starts inside the sandbox. `web-videos` tells workers how to download a linked video and look through its pictures. `make-pictures` tells workers and the Lead the ways to make a picture, what each is good for, and how to describe one that is generated.

The library folder is a read root, and the agent opens the files with its own read tools.

## The MCP proxy and credentials

### The MCP proxy

`internal/mcpproxy` is the only MCP server agents talk to. It is served at `/api/mcp/proxy`.

- `Proxy.Open` makes one session per channel with a random bearer token.
- The runner gives that token to Claude in a private file (`privateConfig` in `runner/mcp_proxy.go`), and to Codex as its one `mcp_servers` entry. The private files are in the data folder's `private`, which Claude's own tools and sandboxed commands and checks can't read. Each start removes the ones a crash left. All of the operator's own Codex servers are disabled for the thread (`codex_mcp.go`).
- The session serves the app's internal tools (`mcpproxy.Internal`: `run_check`, `get_finished_work`, `run_host_command`, `post_message`, `read_chat`, `read_history`, `send_collection`, `save_skill`, `find_programs`, `note_finding`, `make_picture`, `publish_version`, `offer_project`). `openMCP` tells each of them where the calling agent works (`workplace`).
- It forwards `tools/list` and `tools/call` to the operator's servers that are switched on for that role in that project (`openMCP` in `bench/session.go`).
- A few big servers have hundreds of tools. Codex loads their descriptions when it needs them. The runner gives Claude its `ToolSearch` (`args` in `runner/claude.go`), so that it can do the same, and the app's own tools are marked to be loaded from the start. A Claude session that began without the search stays without it when it is resumed.
- Each call first asks `Scope.MayCall` whether the agent may make it now. `Store.MCPRules` (`store/mcp_tools.go`) answers from the saved settings, never from what the session opened with: how the server is set for the role, and what the operator decided about the tool (`projectTools`). So a server that is switched off for the role, changed or removed is refused in an open session too, and its tools leave the list. So does a tool that is never allowed. A session never gets a server that wasn't on when it opened.
- When the rules don't say, `Store.MayCall` posts a card and waits. The card is the only record of the wait. It is a question card of kind `mcpTool` that the engine doesn't see (`openQuestions`): it holds up no part, and the press goes to the call instead of an agent (`answerCall`). Whatever ends the call closes the card: its turn's end, a decision in the settings, or the server switched off. `QueueControl` closes the cards at Pause and Stop, and until the engine has followed that press nobody is asked (`pressed`): a Pause would otherwise wait for a turn that waits for the operator. `ResetPresence` closes those that a crash left. While one is open, a project at work shows as waiting (`statusSQL`), without a word of the engine's.
- `mcpproxy.Background` holds such a call (`Ask`) beside the agent's commands. When a message comes for the agent, or after an hour (`answerTime`), the call returns and says to make it again, which takes the same wait up. An answer counts for one call. `SessionOptions.ToolTimeout` is longer than that, so that no provider gives the call up first.
- `Config.process` (`bench/servers.go`) makes the process of a command server. The operator's own on this computer start as they are. One that the app gets itself (`npm:` or `pypi:` in place of a program, `lists`, or a repository, `tools.FromRepository`), or that is another computer's, runs through `checks.Executor.Server`: behind the write fence with this computer's access level, also at Low, because no browser starts in a CLI's sandbox. A Lead's runs in the scratch folder. `npx` and `uvx` come with programs the app installs (`runners`), and the yes to the server is the yes to those. The same server starts in one session at a time (`Proxy.alone`), because two `npx` of the same package break each other's download. What a first start leaves half done, such as a build that was cut off, can break every later one. So the server's cache is emptied before each start until it has started once (the file `started` in it).
- `github:owner/name`, `gitlab:…` or `forgejo:…`, with or without a release's tag, is a server from a repository's releases (`tools/releases.go`). What is special to a host is in the table `hosts`. GitLab and Forgejo can also be servers of the operator's own, with the address before the owner. `mise lock` finds the file for a system and its SHA-256 without installing anything. GitHub names that for every file. For the others `mise` looks for a file with checksums in the release, or downloads the file. So that it does this only about once a day for the same release, it gets its notes (`mise.lock`) of the last look back. Only the main computer asks the host. The key for that is the token of the operator's sign-in to GitHub (`MCPOAuth.GitHubToken`), or the value `REPOSITORY_KEY` of the server's `env`, which is taken out before the server starts or another computer gets the `env`. `mise` gets it in its environment for the look, and `Tools.asked` sends it only to the host's own address, because a release can link to files elsewhere. So private repositories work and no other computer gets the key. What the app found is kept in `releases.json` beside the allowed programs, without the key, for when a host doesn't answer. Another computer asks the main one for the SHA-256 (`release` call) and gets the file through it (`/release/` in `Computers.serve`, `Tools.Archive`), checks it, and unpacks it into `releases` beside the installed programs. The program is the one called like the repository. At its start the app keeps the release of each repository that was used last (`dropOld`).
- A part names a server that isn't there yet in its `needs`, and a worker in its `blocked` report: a name, `command`, `what`, and `key` when it needs one: the environment variable for it and the page where the operator gets it. `Config.Addable` checks it. The access card has them in its `Permission`, and the yes adds the server in the same transaction (`addServer` in `store/permission.go`) and switches it on at Ask first. The key that the operator enters on the card goes into the vault before that (`saveCardKey`), under the ID that the card's server gets (`cardServer`), and never into a message. From then on it is like any other of the operator's: `settleAccess` takes the command out of the plan, so one that they remove doesn't come back by itself.
- The servers that a part names in `needs` start before its agent (`Session.Start`), with five minutes for the first download. One that doesn't start is a `mcpproxy.StartError`, and the part goes to another computer (`notThere`), or its reason to the Lead.
- An agent on another computer has its session there, and the project's web servers (those with a URL) in a second one on the main computer (`ServersElsewhere` in `bench/servers.go`). `Scope.Main` connects the two: the session there asks for the tools (`Session.Offers`) and passes on each call (`Session.Call`). So the main computer makes the connection and decides about each call, as for an agent here: a card is posted and its call waits there (`desk.waits`), and a short break of the connection doesn't end that. Its command servers run there, in the agent's own session (`Main.Commands`), but the main computer has the permission: that session asks it for the rules before each list and for each call (`Main.Rules`, `Main.MayCall`), and for the command and the keys when the process starts. The servers that the other computer has itself are its operator's, who allowed all their tools by setting them up. Of the web servers only the names, the tools and the whole answers go over. When a call fails, the other computer reads what the server itself said, or that it can't be reached, never where it is.
- All servers start side by side and get 15 seconds to list their tools. One that doesn't answer in time is left out, and the agent has the app's tools and the other servers' (`Session.refresh`).
- A session that closes ends its open calls first, because a server may never answer one.
- The project's settings show a server's tools through a session of their own, which only lists them (`ServerTools` in `bench/session.go`).
- On GitHub's MCP host, only read-only tools are offered.
- A tool description or answer that contains a stored secret is withheld.

### Credentials

MCP secrets and OAuth tokens, including the GitHub App sign-in, live in the system credential store (`internal/credential`: `system.go`, `system_darwin.go`, `system_linux.go`, `vault.go`): on Linux and Windows through `zalando/go-keyring`, on macOS through `keybase/go-keychain`. Each server has one fixed name there, made from the data folder and the server's ID. A new value overwrites the old one, and it goes with the server. A long value is split into pieces, because Windows limits their length. The database keeps only which keys a server has and whether it is signed in.

- On macOS the app makes and reads its Keychain items in its own process. macOS then ties them to the app's signature (the signing team, and the program's identifier), so an update still reads them and another program can't without the operator's password. `go-keyring` uses Apple's `security` program there, and an item made with it is open to every command that runs `security`, also inside our fence, Claude's sandbox and, with network access, Codex's. Don't close this in the fence: at Low the CLIs' own sandboxes apply, and refusing the Keychain would break the operator's own sign-ins at High.
- A build nobody signed (`go build`, or `make app` without `SIGN`) is known only by its exact content, so macOS asks for the password after each new build. Give a trial build a data folder of its own.
- What versions up to 0.4.0 saved through `security` moves at the start, before any agent runs (`Vault.TakeOver`). The old value goes only once the new one has been read back. One that couldn't be moved, because the Keychain was locked, shows as locked until the next start, and saving or removing it clears the old place too.
- The Secret Service and the Windows Credential Manager usually answer every program of the operator, so there a command may read the values. "Commands outside the sandbox" in `docs/safety.md` says so.
- Secrets are written before the row that names them, so a refused write changes nothing.
- When the credential store is locked, the MCP routes return 503, also for removing a server with a secret.
- A Linux computer without a desktop usually has no Secret Service. There the values, and the key with which the computers know each other, go in `secrets.json` in the data folder, which only the account can read. The first value decides that for good, by asking the session bus whether it has the service or can start it: some come a few seconds after the app, or are installed later. The file has `null` where the service has the values. A store that is locked or refuses is no reason for the file: saving fails then. Backups don't have it.
- OAuth and GitHub device sign-in are in `server/mcp_oauth.go` and `mcp_device.go`.

The app never handles provider logins. Each CLI uses its own sign-in.

## The server and the web UI

### Sessions

`Server.LaunchURL` mints a one-time token (valid for 2 minutes) in the `#t=` fragment. `POST /api/session` exchanges it for an HttpOnly, SameSite=Strict cookie, stored hashed (`browser_session`). Every request and every heartbeat of an open page's event stream moves its end on, so it ends after 30 days without use (`sessionIdle`). The cookie has no end date of its own, so a browser may drop it when it quits. An end date would always put it on disk, where an agent's command could read it. A browser also drops it at other times, so an open page keeps the session's value from its snapshot (`sessionKey`) in memory only. When a request comes back with 401, it exchanges that for the same cookie at `POST /api/session` and sends the request again (`signedIn` in `http-engine.ts`). A closed or reloaded page has no key any more. The running app never hands a link to another program: a second start gets back only whether the browser opened. With `--no-browser` it makes the link's token itself, gives the app the token's hash (`Server.Expect`) and gets the page's address back. It must first write `.open-request` in the data folder, which a command behind the write fence can't do. Such a command could otherwise ask for a link and read it from the browser's arguments, or make one.

Every route checks the host and the session, and every write checks `Origin`. The host has to be `127.0.0.1` or `localhost`, with any port, so that the page of a computer without a screen works through an SSH tunnel. `Origin` has to be exactly the address the page came from, so a page on another local port is refused. A browser keeps the cookies of all ports together, so the cookie's name has the port in it when that isn't the app's own. Routes are registered in `server.routes`. The rules for each route are in `contract/api.md`.

### The event stream

Store writes append to the `events` table with a sequence number and wake the readers (`EventsChanged`).

- `GET /api/snapshot` returns everything at one sequence.
- `GET /api/events` streams sequenced events from there over SSE, plus `activity` lines, `usage` and `computers`, which aren't sequenced (`streamEvents`). The page (`App.tsx`) draws once for everything that arrives together, and marks an open chat as read once for each new message, not for each event: being read is an event too.
- A cursor ahead of the log, or with a gap, gets `resync`.
- A page that connects again looks whether the app now serves another build of it (`renewPage` in `http-engine.ts`). If so it reloads itself, once no text is typed, no file attached and no picture open.
- When the app hasn't answered for 20 seconds and isn't updating itself, every open page says so until it is back (`away` in `http-engine.ts`).
- The line under a chat (`store/activity.go`) is in memory only. Each agent at work has one `ActivityHandle` for the project chat and its part's thread. It shows the step that has run longest and since when: what the agent says a `run_host_command` does (`doing`), the check, a connected tool, or what the provider reports (`showStep`). Of several agents, the project chat shows the one that has been at the same step the longest, and how many more are at work; the **Now** tab shows each part's own.

### Several computers

One installation is the main one, with the projects, and others can belong to it (`store/computers.go`). The settings record remembers the role, the other computers, the computer an operator chose for a project (`ProjectComputers`; none lets the app choose) and what an agent found out about working on a project there (`ProjectReadiness`).

`internal/link` is the connection: TLS with a key on each side, pairing with a code, calls that outlast a short break, and requests of the helping computer to the main one. It passes messages on and knows none of them. `internal/transfer` moves a part's files. `internal/remote` has the two ends of a bench on another computer, and `messages.go` there is all they can say. Two things there make the other computer run something besides an agent. `install` names a program from the installer's own list, which the app there gets for itself in its own `tools/`. And an agent's session can have the project's command servers, whose command the other computer asks for (`server`, and `program` for what to install first). They can write only where an agent's command can:

- `remote.Computers` is this computer's end, whichever of the two it is. For the engine it lists the computers with what they can do now (`bench.Computers`), and for the pages it is `server.Computers`.
- On the main computer, `away` (`main.go`) is the `bench.Bench` and `place.go` the `bench.Place` with its sessions and turns. A turn there is a call that lasts as long as it does and sends its events. The engine's own tools and the project's web servers stay here (`desk`): the agent's call of one comes back as a call, and so do the files it names for the engine's. A call counts only for a session that this connection has open, and for a tool that the session was offered. It ends with the session.
- On the other computer, `helper.go` runs the same `bench.Local` for them, with that computer's access level and MCP servers (`bench.Config.Helps`), next to the project's. When two have the same name, the agent gets the project's web server, but that computer's own command server. `Finish` waits until it has heard that work ended well, so that the next one there begins with its warm folders (`KeepWarm`). The worker gets the plan's check to read and passes `run_check` the command that proves the same there.
- `mirror.go` sends the files that texts for agents name, which can be the context packet, the chat's files and those that the operator wrote about in this project (`Store.WrittenPaths`), and the skills that a session was given, and puts their paths there into the texts. Nothing else goes over for being named, because a text can quote what the other computer said.
- An attempt is one part's folder there. `Worktree.On` and the name in `Worktree.GitDir` find it again after either app was started anew, so nothing else is saved. When its work is over, the helper removes it (`drop`), and tries again with growing pauses while a program there still holds it. After each check and turn the work comes over and stays on an archive ref here (`workspace.LastWork`). A turn ends here only once its work has come, unless it was stopped, and what was packed for the customer comes with the check.
- When the connection is gone for longer than `link` bridges, everything ends with `bench.ErrAway`, also in the engine's calls, and the agents there stop. That is also so five seconds after the app begins to end, so that it doesn't wait for a computer that has just gone away. `Resume` takes the folder up again, and the other computer hears which submodules the part may write in now. `Save` has it send what a stopped turn kept back. `bench.ErrGone` means it isn't there, and a new one anywhere goes on from the last commit (`Job.Commit`).

What comes from another computer counts only for the attempts it was given, and is checked, cut and shown as plain text. Its debug logs only go into its own folder of them, under the names that `debug.create` gives, and nothing reads them.

The app doesn't wait for the connection when it starts, because the system may ask the operator first whether it can read its key. Until then the others count as away.

The server reaches the connection through `server.Computers`. `View` is everything the pages show at this moment, and `Changed` makes the event stream send it again. Who works where comes from the lines of activity (`store.AtWork`), which the connection reads whenever it measures. The connection saves what must last with the store: `SaveComputer`, `RemoveComputer`, `SetMainComputer`, `SaveReadiness`. Its errors for the operator are `store.ComputerError`, which the API passes on as they are.

#### Which computer does what

The chat, the plan, combining and the delivery are always on the main computer. A part, with its checks and its Reviewer, and the Tester's run go to one of the computers that `Config.Computers` lists. Without it, or with nobody in it but this computer, everything is here and nothing of this section happens. `internal/project/computers.go` has all of the decisions, except for the choice itself, which is in `internal/bench/choice.go`:

- **Who gets it.** `bench.Choose` is the one rule. When the operator chose a computer, only that one counts (`bench.Only`): the one they asked for in the chat, which the Lead names in the part's `computer`, or else the project's in `ProjectComputers`. A name that isn't in the list is refused in a plan (`validateComputers`), and when that computer is removed later, the part is like any other. When the chosen one lacks something, the Lead hears of it, and once the operator chooses another one, the part goes on there. A part that was begun elsewhere moves to the one they asked for when it starts the next time, unless that one is away for long (`stays`). Otherwise a computer can do a task when it is reachable and ready for the project, has disk space and a provider that may do it, and has what the plan says the task needs: the `system`, the access level, the MCP servers and the programs (`Demand`). The project's MCP servers count as there everywhere (`ownRules`), except on a computer where one didn't start: `remote.Computers` remembers that for an hour, or until that computer connects again or gets another access level (`broke`, `Computer.Broken`), and doesn't give that server to agents there meanwhile (`commands`, `start`). A server that isn't there sends the task elsewhere and never counts against the computer. A program that the app couldn't install on a computer is remembered for an hour too (`Computers.installed`, `Computer.NoPrograms`), so the tasks that need it go elsewhere at once, unless the operator chose that computer: then the app tries again. Of those, the main computer among them, the one with the most room gets it. `Room` (`bench/room.go`) is how many more tasks fit, by the free cores and how fast one is, or by the free memory when that is less. A task takes the same amount everywhere, two cores of an M1 and 3 GB, so a weak idle computer doesn't win over a strong one that is half busy. Each computer measures itself every five seconds, and has one core sort some numbers for 20 ms (`CoreSpeed`). Work beside it can only make that look slower, so the best result since the start counts. A task that was just given counts against its computer for two minutes, until the measurement can show it, so tasks that start together spread out. One that already has the project's files wins when two are about equal. One with less memory than a task takes (`Small`) gets none and isn't tried out. A full computer is no reason to wait: the worker limits do that. When the only one that can do it is away for less than ten minutes, or an agent still finds out there whether the project can be worked on, the part waits for it. What nobody can do goes to the main computer, where the card asks for what is missing, or to the Lead when it needs another system. The debug log has each choice, and why the others weren't taken.
- **Ready for a project** (`ready.go`). The Scout, a small model with `prompts/ready.md`, tries in a copy whether the project can be worked on there, once per project and computer, beside the work. The app first installs the programs of the plan there that the operator has allowed, also those it couldn't install before. It tells the Scout which ones it couldn't, because they aren't made for that kind of computer for one, and to leave out the tasks that need them and go by the others, because those tasks go elsewhere (`AboutPrograms`). A task that can't go there anyway, because it needs an MCP server, an access level or a system that computer doesn't have, isn't mentioned to it: that says nothing about the project. Neither is one that waits for the yes to a program. When only programs are missing, it names them in `programs`, and if the app can install them all (`Installable`), the answer counts as a yes: the first worker there that needs one gets it like any other missing program. It has 75 minutes, also for a single command, because the first import of a large project can take that long. When the answer is yes, the first part there begins with the ignored folders it leaves. `ProjectReadiness` keeps the answer. A trial that fails by itself, such as without any allowance left there, counts as a no that is asked again after an hour (`untriedAgain`). **Check again** deletes the answer, and so does another access level or other MCP servers there, when that changes while the main computer's app runs (`remote.Computers.note`). A part that lacks access there, or a program that the app can't install there, just goes to another computer, because one part's tool says nothing about the project. The third such part in a row, with none finished there in between, makes the answer no (`notThere`); the count is in memory and starts anew with each milestone and each pause. On the computer the operator chose, the first one does, so that the settings show what is missing. When the same part is finished there after all, that makes it yes (`finishPart`).
- **A part stays with its computer** (`Worktree.On`). Whatever ends there with `bench.ErrAway` is no failure: the part is ready again, like after a restart of the app (`notThere`). For ten minutes from when the computer was last seen it waits without a worker's place (`withoutAwaited`), and the rest of the milestone goes on. When the computer is back, the part goes on in its folder there. The work itself may be what brings the computer or the app there down, so after the third time in a row without a finished turn it counts as a computer that can't do the part.
- **A part that waits for its turn moves** (`freer`). Some things only one agent at a time can use on a computer, such as its screen or a program that can't run twice. A worker with nothing else left reports `blocked` with `turn_here`, and its part goes on at once on another computer that can do it, if at least two fewer of the project's unfinished parts are there, or none at all and it hasn't waited there before (`partFacts.waited`). So they spread out and don't go back and forth. The app doesn't know what the agents there use at the moment. The same rule decides again when its new folder is made, and when there is no such computer any more, or the folder can't be made there, the part goes on in its old one. It goes along the way described next, and counts neither as a stop nor as something the Lead has to look at. Without such a computer it waits like any other. The Lead's context says which parts are on which computer (`computerView`).
- **Another one takes over** after ten minutes, or when the computer was removed or has disconnected itself (`left`), the part couldn't go on there, or the Lead has given it to another system. A usage limit there is no such case, because all computers work with the same accounts: it counts like one here (`switchProvider`, `waitForProvider`). Only when another computer can do the part (`other`) and is signed in to a provider that this one doesn't have, it goes there. What a part turned out to need there is added to the plan (`alsoNeeds`), so the next computer has it. The rest of what turned out is in `partFacts`, in memory only, with the reason why a computer couldn't do it: the debug log has that, and the Lead reads it when nobody else can. The new folder starts at the first one's base and is moved to the last commit that came from there (`workspace.LastWork`, `Job.Commit`), which is kept for the new folder too (`KeepWork`), so combining takes all of the work. Its worker always gets a turn, even after a check that passed: files that Git leaves out aren't there. A line in the part's thread sees to that also after a restart, because `PartReport` counts no check from before it.
- **The check** is text for the agent on another computer. Its `run_check` takes the command that proves the same there, so no command comes from the main computer without an agent.
- **A merge conflict** is resolved on the main computer with the worker's model, or with another one of the project's cost profile when nobody is signed in here who has it (`Policy.InPlaceOf`).

A computer that belongs to another one shows only `ThisComputer`, **App & storage** and **About** (`settingsTabs`). An installation without projects asks for its role first (`asksRole`).

### Where the UI code lives

- `web/src/main.tsx` renders `ui/App.tsx`.
- `web/src/http-engine.ts` handles the session, the API calls and the event stream.
- `web/src/store.ts` reduces events into state.
- `web/src/contract.ts` holds the wire types. Keep it in step with `contract/api.md` and the Go types.
- The screens are in `web/src/ui`: `Sidebar`, `Chat`, `Message`, `Composer`, `Thread`, `Live` (the right panel), `Settings`, `Computers`, `Mcp`, the `Project*` settings panels, `FolderBrowser` and `Overlays`.
- Pure helpers (`cards.ts`, `draft.ts` and others) are tested in `web/src/test` with `node --test`.
- Styles are in `web/src/styles`.

### Other packages

- `internal/launch` runs **Open project** and **Run project**. A file opens with the system's own opener. A Linux program starts by itself, since that opener starts none.
- `internal/transfer` moves a part's files between the main computer and one that helps it. The main computer keeps repositories of its own for each attempt at a part, apart from the operator's, and serves only those: `out` has the commits the other computer may read, without their history, and `in` takes its work on one ref. Git itself would hand out anything it finds by its hash, so the server reads what a request asks for first. `Attempt.Take` brings the work into the operator's repositories after `workspace.Adopt` has checked it as `Commit` checks a copy here. Large files and those for the customer go by their hash, so a broken transfer goes on with the file it was at. So do the finished files of the parts before: `Attempt.Offer` lists them, and `Client.Receive` gets those that aren't in the part's folder yet, nor in one of the project's others there. A file that the other computer can't have, such as a link on Windows, is left out with a line in the log.
- `internal/update` reads the public release list, and puts a new version in the app's place when the operator asks for it: see [Updates](#updates).
- `internal/platform` covers start on login, keep awake, free disk space (`AdmitWork`), file locks and process groups, for each OS.
- `packaging/macos` is the Mac app around the program (`make app`). The Finder starts its script `open`, which gives the program the `PATH` of the operator's shell and ends. The program runs on its own then, so opening the app again is a second start. With its icon in the menu bar macOS counts the program as the running app and only tells it about that, so `tray_darwin.m` starts the script itself. The icon has the main thread, and everything else runs beside it. The login entry starts the program itself and names the app's bundle ID, which `Info.plist` and `login_darwin.go` share, so macOS can show the app's name and icon.
- `packaging/linux` is the download for Linux (`make tarball`): a plain folder, because an AppImage runs from another temporary folder each time, and the login entry and the second start need one place. Its script `open` does what the one on macOS does, and writes the applications menu's entry with the folder it is in. Over SSH or without a screen it passes `--no-browser` and waits until the program has said how to open the page (`linkText`). Without a desktop the login entry is a systemd service of the account (`login_linux.go`), with lingering, so it starts with the computer. `KillMode=process` lets the new version go on after an update, when the one that systemd started ends. `.github/workflows/linux.yml` tests, builds and packs it for amd64 and arm64 on the oldest Ubuntu GitHub has, and `smoke-test` there opens the packed one from its folder, the menu and the login entry.
- `packaging/windows` is the logo and the smoke test of the Windows download (`make app` there). The program is linked without a console, or a window would open with it. So it joins a hidden one, and what it starts opens no windows either (`platform.HiddenConsole`). `.github/workflows/windows.yml` runs all tests on Windows, builds the download and tries it.
- `site` is the download page on GitHub Pages, plain HTML, CSS and one script. The script asks GitHub for the newest release and finds each system's file by the end of its name (`-macos-arm64.zip`), so those endings stay as they are. Without an answer the button leads to the release on GitHub. `.github/workflows/pages.yml` publishes the folder when it changes on `main`.
- `internal/gittest` makes real repositories for tests, and `internal/shell/shelltest` makes programs out of shell scripts.

## Rules for changes

- **No backwards-compatibility code.** The app reads only what this version writes. A database at another version is refused at startup, and saved state is read only in its current shape. A change may change saved formats freely; bump `schemaVersion` when the tables or the saved state change. Write no upgrade code, legacy flags or readers for old state, old clients or old copy layouts.
- **No edge-case patches.** If a situation needs special-case code, the design is wrong. Make the case ordinary, or let Git, the host or the agent decide. A second special case in one area means that area gets redesigned.
- **Only the app runs Git.** No agent runs `git` or `gh`, for any reason. When an agent needs something from Git, the app fetches it and puts it in the turn's input.
- **Agents judge.** Don't write Go code for a judgment the Lead can make, such as what a file is, whether to commit it, or which folder is meant. Give the Lead the facts and a schema field instead.
- **Cross-platform only.** Every feature works the same on macOS, Linux and Windows. Write no project-, tool- or OS-specific rules (for example for Unity or one OS's dialogs) in app code. Use in-app equivalents instead of native OS features.
- **Use the existing tools.** Git does what Git does, run as the operator would run it. Use GitHub's MCP server for its pull requests, the CLIs' own sandboxes, schemas and usage commands, and the system keychain. Local Git is required. Every feature works with no remote or any remote, and what GitHub adds is used only when the remote is GitHub.
- **Tests cover the app's own behaviour.** Test through the public interface, with expected values taken from the requirement. Never test Git, the CLIs, the harness or the OS, and never break app code to test the tests. Delete tests that only pin removed internals. Run the affected packages before every commit, and the full `make test` once per task.
- **Subtract before you add.** Delete the old path in the same change that adds the new one. Unless the task names it, don't add a hold kind, a saved `projectState` field, a guard or a compatibility path. Derive from Git or the store instead.
- **The structure ratchet.** `go test ./internal/structure` measures:
  - the Go lines in `internal/project`, `internal/bench` and `internal/workspace`;
  - the `projectState` fields;
  - the hold kinds;
  - stored Parked writes;
  - compatibility markers;
  - `Draft` mentions.

  It compares them with `internal/structure/baseline.json`. A number above the baseline fails. A number below it also fails until you lower the baseline in the same commit; the failure names the new value. Only the Go lines have room: they may grow by up to 1,000 (`room`), for fixes and features. Identifiers in `gone` may never return. Raise a number only when the task truly needs it, and only by the minimum.

  To re-measure, run `STRUCTURE_WRITE=/tmp/measured.json go test ./internal/structure` and copy the `metrics` it writes into `baseline.json`. Keep the `gone` list.
- **Docs change with the feature.** `docs/` describes every user-facing feature and `contract/api.md` lists every route, event and type. Update them in the same commit as the change. Do the same for this file when the architecture changes.
- **Commits.** Each commit has one purpose, every changed file and passing tests.
