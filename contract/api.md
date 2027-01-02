# Engine and UI contract

Slop Machine serves the UI and this API on IPv4 loopback. The handlers are in `internal/server`. The TypeScript wire types and client calls are in `web/src/contract.ts` and `web/src/http-engine.ts`. IDs are opaque strings. The local operator ID is `operator`. The Shop channel ID is `shop`; a part's thread channel ID is `thread:<partId>`.

## Rules for every route

- Requests must use the host `127.0.0.1` or `localhost`, with any port: a tunnel can have another than the app. Writes need `Origin: http://<host>` with that same host and port, and an `Origin` that comes with any other request has to be that too.
- JSON bodies need `Content-Type: application/json` (otherwise `415`), are at most 64 KiB, and must not contain unknown fields.
- Errors are `{ok:false, error}` with a plain-language message. Invalid input is `400`, a missing record `404`, an unsupported request `422`, anything else `500`.
- Unknown `/api` paths return `404` "Endpoint is not available".
- Responses carry `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` and `Cross-Origin-Resource-Policy: same-origin`. The UI's assets also carry a Content Security Policy.

## Session

The launch link carries a one-time token in the `#t=` fragment. The app opens it in the browser, or prints it with `--no-browser`. A second start with `--no-browser` makes the token of its link itself, and the running app only gets the token's hash. The client sends it as `Authorization: Bearer <token>` to `POST /api/session` and removes the fragment. A token is single-use and valid for 2 minutes. The response is `{ok:true}` and sets the HttpOnly, SameSite=Strict cookie `agentchat_session` with `Path=/api`. When the page comes through a tunnel, from another port than the app's, the name ends in `_<port>`. A browser session ends after 30 days without use: every request and an open event stream keep it going. The browser may drop the cookie at any time. `POST /api/session` with the snapshot's `sessionKey` as the bearer token sets the same cookie again while the session lasts. Every route below needs it, except `/api/session`, `/api/mcp/proxy` and `/api/mcp/oauth/callback`.

## Snapshot and events

`GET /api/snapshot` returns a `Snapshot`: `seq`, `me`, `projects`, `channels`, `messages` (by channel), `parts`, `milestones`, `members`, `inbox`, `usage`, `settings`, `activity` (per channel, what is being done there: `{text, since?, others?}`), `reactions` (up to six of the operator's own emojis, most used first), `agentRuns`, `agentProblem`, `sessionKey` (see Session; the UI keeps it in memory only) and `computers` (see Computers).

`GET /api/events?since=<seq>` streams server-sent events. A reconnect uses `Last-Event-ID` when present. The stream starts with `: connected`, an activity reset, one `usage` event and, when the app can connect computers, one `computers` event. Sequenced events carry `id: <seq>`; apply them in order and ignore duplicates. A `keepalive` event comes every 15 seconds with the current usage: a client that hears nothing for longer has lost the connection, also when its browser doesn't say so, and connects again. `resync` means the cursor is ahead or has a gap: load a new snapshot.

| Event | Data | Sequenced |
| --- | --- | --- |
| `message.created`, `message.updated` | `Message` | yes |
| `project.updated` | `Project`, with its live `launch` | yes |
| `channel.updated` | `Channel` | yes |
| `part.updated` | `Part` | yes |
| `milestone.updated` | `Milestone` | yes |
| `member.updated` | `Member` | yes |
| `inbox.updated` | `InboxItem` | yes |
| `settings.updated` | `Settings`, with live runtime fields | yes |
| `resync` | `{}` | yes (also sent when a project is removed) |
| `activity` | `{channelId, text, since?, others?}`: `since` is when that began, and `others` how many more are at work there; an empty `text` clears it | no |
| `usage` | `{usage: ProviderUsage[]}` | no |
| `computers` | `Computers`, whole, each time something about them changes | no |

## Messages and chat

| Route | Request | Response |
| --- | --- | --- |
| `GET /api/messages` | `channel`, optional `before` (exclusive seq), `limit` 1–200 (default 200), `threadOf`, `pinned=1` | `{messages}`, oldest first |
| `GET /api/search` | `q` (up to 200 characters), optional `projectId`, `offset`, `limit` (default 50) | `{hits: SearchHit[], next?}`: those with the words of `q` in the same order first, the newest at the top, then the others by how well they match, also with only some of the words. `next` is the offset of the following ones. In a `snippet`, the characters U+0002 and U+0003 are around each word that matches. `#12` finds the message with that number first, as `named`, or the question when that message is a pressed answer |
| `POST /api/send` | `SendCommand`: `clientId`, `channelId`, `text`, `ping`, `attachmentIds` (up to 10), `targetMemberIds` (the agents it is for; empty for the lead), optional `replyTo`, `skill`. A reply to an agent with `ping` is for that agent, and one to a worker's open question is for that worker also without; `targetMemberIds` go before both | `{ok, message}`, the first of its rows |
| `POST /api/answer` | `messageId`, `clientId`, and `text` or `optionId`. A folder chosen for a card is `optionId: "folder"` with its path as `text` | `{ok, message}` |
| `POST /api/control` | `projectId`, `clientId`, `action`: `stop`, `pause`, `pause-now` or `resume`. The text of a sent message never controls a project. | `{ok, message}` |
| `POST /api/edit` | `messageId`, `text` | `{ok, message}` |
| `POST /api/delete` | `messageId` | `{ok, message}` |
| `POST /api/react` | `messageId`, `emoji` (up to 64 bytes, no spaces), `on` | `{ok, message}` |
| `POST /api/pin` | `messageId`, `on` | `{ok, message}` |
| `POST /api/unread` | `messageId` | `{ok, channel}` |
| `POST /api/debug` | any object | `{}`. The page's report for the debug logs, dropped while they are off |
| `POST /api/debug/open` | `{}` | `{ok}`. Opens the logs' folder on this computer, or `409` "There are no debug logs yet." |
| `POST /api/read` | `channelId`, `seq` | `{ok, channel}` |
| `POST /api/inbox` | `id` | `{ok, item}` |

- A send retry with the same `clientId` returns the saved message. A message needs text, a skill, or an attachment. Messages go to the Shop or a project channel. With `threadOf`, `GET /api/messages` on a project channel returns the part's thread together with what the chat says to and from its worker.
- `targetMemberId` names the agent a message is for, on the operator's messages and the agents' own. One for several agents is a row for each. On the operator's, `copyOf` is the ID of the first row on the others: they have the same files, `GET /api/search` finds only the first, and `POST /api/edit`, `/delete`, `/pin` and `/react` on one of them change all. What the leads of connected projects write to each other is in both chats: the other project's lead is `lead:` with its project's ID, its author name is "Lead of" and the project's name, and `copyOf` is the row in its own chat. Each worker here whose part waits for that lead gets a row of it too. An untagged message of the operator is for the lead; an agent's is for the operator. `instead` says why the lead answers the operator's message and not the agent it is for, in words that follow that agent's name ("has finished"); it is set while the message waits, and stays. `waiting` is true on the operator's message until the lead has handled it, or the worker that has it has written to the operator or reacted to it, and on a press of Stop, Pause, Resume or Remove until the app has.
- `skill` sends a library skill as `/skill`; `text` is what follows it. It goes to each tagged agent, else the lead. In the Shop it goes with the request.
- `reactions` on a message lists `{emoji, by?}`: `by` is the name of the agent that reacted, and without it the reaction is the operator's. `POST /api/react` changes only the operator's. One that is put on, not taken off, also goes to the message's author and the lead while they work.
- Only the operator's own messages can be edited or deleted. `edited.consumedBefore` says an agent had already read the old text, or what was deleted. That agent then gets the new text, or hears of the deletion, like a new message: at once in its running turn. An edited message is `waiting` again until the new text is answered. Of a deletion nobody hears once the work since is delivered or the worker has finished, and in the Shop nobody hears of either.
- An answer to a question with a `permission` must use `optionId` (`allow_permission` or `decline_permission`; on a card of kind `mcpTool` also `always_allow` and `never_allow`). The kind `connectProject` asks whether this project's lead may write to another's, `publishVersion` whether the app may put a version online, and `toolProject` whether a tool that agents built becomes a project of its own. Typed text there returns `400` "Press Allow or Deny on this card. To say something about it, write in the chat." Any other question takes an `optionId` or `text`. A press on an `mcpTool`, `connectProject`, `publishVersion` or `toolProject` card leaves no message: `message` in the response is the card. When the `permission` has a `key`, `allow_permission` needs the key itself as `text`, or it returns `400`. It is saved with the servers' secrets and is in no message.
- A start card's option is `start`. `folder`, with the path of a new folder as `text`, moves a project the app created there. A correction is an ordinary message in the chat.
- A Shop question with `folderPicker: true` takes the answer in any words as `text`, or a folder chosen with `GET /api/folders`.

## Folder browser

`GET /api/folders?path=<path>` lists subfolders for **Choose folder**. `path` may be absolute, `~` or `~/…`; without it the listing starts at home. It also needs an `Origin` header or `Sec-Fetch-Site: same-origin`. The response is `FolderListing`: `path`, optional `parent`, `home`, and `dirs` with `name` and `path`. Files, dot folders and symbolic links are left out. Browsing grants no access.

## Projects

| Route | Request | Response |
| --- | --- | --- |
| `POST /api/project` | `projectId`, optional `profile` (`budget`, `balanced`, `all_in`, or `null` to follow Settings), `mcpServers` (replaces the whole map of `{lead, worker}`, each `off`, `ask` or `all`), `access` (`low`, `medium`, `high`, `full`), `push` (`inherit`, `allowed`, `denied`) | `{ok, project}` |
| `POST /api/project/look` | `projectId`, optional `name` (at most 80 characters) and `icon`: an emoji, the `url` of a picture uploaded to the project's chat, or empty for the first letters of the name | `{ok, project}` |
| `POST /api/project/rule` | `projectId`, `id` (empty for a new rule), `text` (empty to remove it; at most 600 characters). The agents at work get the change, and the Lead a line in the chat | `{ok}` |
| `POST /api/project/tool` | `projectId`, `server` (its ID), `role` (`lead` or `worker`), `tool`, `allow`: `true` or `false` for good, `null` to be asked again | `{ok}` |
| `POST /api/project/folder` | `projectId`, optional `anyway` and `files`. Brings the finished tasks into the project's own folder. `files` are the operator's unsaved ones that are in the way, `programs` have the folder open, and `protected` are write-protected folders that get something: nothing happened then. `anyway: true` goes ahead. It puts the unsaved files aside for the update and back after it, and opens the protected folders for it, when the request names them all in `files`. `note` says what came of it | `{ok, files?, programs?, protected?, note?}` |
| `POST /api/project/folders` | `projectId`, `path` | `{ok, project}` |
| `POST /api/project/folders/remove` | `projectId`, `folderId` | `{ok, project}` |
| `POST /api/project/remove` | `projectId` | `{ok}` |
| `POST /api/launch` | `projectId` | `{ok, url?, running}` |
| `POST /api/launch/stop` | `projectId` | `{ok, running}` |

- Omitted project fields are unchanged. Turning on a setting that an open access card asks for settles that card as allowed. `pushAllowed` is the effective, read-only result of `push` and the global `allowPush`. `folderBehind` counts the finished tasks and the changes others made online that are not in the project's own folder yet. `notOnline` says why delivered work isn't merged into the main branch online yet, with the pull request; it is absent once it is, and while `pushAllowed` is false. The latest delivery card shows it.
- Adding a folder needs the top folder of a Git repository (`400` "Choose the top folder of a Git repository."). A folder another project owns returns `409` "This folder already belongs to the project X. One repository, one project.". Folders change only while no milestone runs or is held (`409`).
- Remove queues the removal and answers at once. The project goes when its work has stopped and its folders are back (`resync`), and a Shop message says what was done. When it can't (another project is inside the folder, or Git couldn't put a folder back, with Git's message, such as a merge in progress or an ignored file in the way), the project stays, its chat says why, and Remove can run again. Remove returns `409` "Stop the launched project before removing it." while a launch runs. `createdFolder` says whether Remove deletes the folder; otherwise the folder's state is saved on `backupBranch` and reset to how it was when added, with the files that weren't committed put back.
- Launch uses the project's `launch`, recorded by the lead. Kind `open` opens a file of the delivered project, or one in its `Finished` folder, and returns `409` when it isn't there any more, or with its folder's path when it can't be opened there. When that is a program for another system (`system`), it opens the folder it is in. Kind `run` runs the lead's command in the project folder with `HOST` and `PORT` from its URL, and returns the URL once it answers (up to 2 minutes). A command without a URL has a window of its own: it starts, isn't tracked, and its `launch` has kind `open` with the `command`. The browser never sends a command or path. A project queued for removal returns `409`.
- There is no merge route. The lead decides merges and the chat reports them as plain messages.

## Settings

`POST /api/settings` takes a partial `SettingsPatch` and returns `{ok, settings}`. Omitted fields keep their values.

| Field | Values (default) |
| --- | --- |
| `chatter` | `chatty`, `brief` (`chatty`) |
| `notifications` | `mentions_deliveries`, `off` |
| `workerLimit` | 1–64 (4), for all projects together |
| `projectWorkers` | per project ID: its own worker limit, 0 takes it away (none) |
| `role` | `main`, or `helper` for a computer that belongs to another (none: not chosen yet) |
| `projectComputers` | per project ID: the ID of the one computer that does its tasks, `main` for the main one, or an empty one to let the app choose (none) |
| `connectedProjects` | pairs of project IDs (none), as a whole: the leads of the two can write to each other |
| `workAccess` | `low`, `medium`, `high`, `full` (`low`): what agents may use here while this computer belongs to another |
| `reservePct` | per provider `codex`, `claude`: 0–100 (5) |
| `switchWorkersOnLimit` | boolean (true) |
| `startOnLogin`, `keepAwake`, `checkUpdates` | boolean (true) |
| `allowPush` | boolean (false) |
| `debugLogs` | boolean (false). A computer that belongs to another takes over that one's |
| `port` | 1024–65535 (47800), used from the next start |
| `projectsDir` | folder (`~/Slop Machine Projects`) |
| `backupFolder` | the folder for daily backups, or an empty one for none (none) |
| `freeFloorGB` | `null` (automatic), 10, 20 or 50 |
| `profile` | `budget`, `balanced`, `all_in` (`balanced`) |
| `profiles` | per profile: `models`, `maxEffort`, `leadEffort`, `leadModel`, `cheapModel` |

- Model IDs are `provider:model`. In `profiles`, an empty `leadModel` or `cheapModel` is automatic. A patch that removes the selected lead model from `models` returns `400` "Switch the Lead model before removing it from the profile.".
- The limits in `projectWorkers` never add up to more than `workerLimit`. A patch after which they would, also one that lowers `workerLimit`, returns `400` "The projects' own worker limits can't add up to more than the limit for all projects.". Projects without one share what is left, and always get at least one place when one is free. A changed limit holds for the next worker that starts.
- If `startOnLogin` is saved but the system refuses the login entry, the response is `503` "Preference saved. The system change could not be applied.". `loginFails`, read-only, then says that the app won't start by itself.
- `noAgents`, read-only, says why no agent can work on this computer now and what to do about it, with commands in backticks: Codex isn't installed, no CLI works, or nobody is signed in. Without it nothing like that is wrong.
- A `backupFolder` is in `settings.backup` as `folder`, and choosing one, also the same one again, makes a backup at once. A folder that isn't there, or is in a project or in the app's own data, returns `400`. The rest of `backup` is read-only: `made`, when the last one in that folder was begun, `since`, when the last complete one was or else when the folder was chosen, `problem`, what keeps the last one from being complete, and `running`. `settings.updated` tells about each change.
- `POST /api/backup` makes a backup now, if there is a folder for it and the agents run. It answers `{ok}` before the backup is made.
- `POST /api/backup/begin` with a `folder` looks for the backups in it, and with the `id` of one of them begins from that: the app gets it back and starts again. Both answer at once, as `GET /api/backup/begin` does at any time, with how far it is: `{folder, doing, found, problem}`. `doing` is `looking`, `bringing`, `starting` or empty, and `problem` is why the last one failed. `found` has the backups, the latest first: `{id, made, projects, left, problem}`, with the projects' names, the folders that aren't in it and why, and why the app can't begin from it here. After the restart the answer is empty. Without agents it is `422`.
- After that `settings.fromBackup` is when the backup was made, and no agent works. A patch with `goOn: true` ends that.
- `POST /api/returned` says that the operator is back at the page, so finished work that isn't online yet is tried again at once. It answers `{ok}`.
- `POST /api/quit` answers `{ok}` and ends the app. The agents' work goes on at the next start.
- A computer with projects, or that others belong to, can't become a `helper`, and one that belongs to another can't become `main`: `400` with the reason.
- Read-only fields: `computers` (`Computer[]`, those that belong to this one), `mainComputer` (the one this computer belongs to, with its `address`), `projectReadiness` (per project ID and computer ID: `ready`, `missing` with what isn't there in an agent's words, about 300 characters at most, and `at`; without an entry nobody has tried it), `projectTools` (per project ID the tools the operator decided about, as `{server, role, tool, allow}`; `POST /api/project/tool` and the cards change it), `providers` (CLI, version, sign-in state, `account` as in `ComputerNow`, models), `storage` (`appDataGB`, `freeGB`, `freeFloorGB`, `atFreeFloor`), `startPort`, `activePort`, `appVersion`, `appCommit`.

## Computers

`Computers` is what is known of the computers that work together: `computers` (`ComputerNow[]`, this one first, with the ID `main`), `adding` while a code is shown (`addresses`, `code`, `until`), and on a computer that belongs to another `main`, that one as a `ComputerNow`. The snapshot has no `computers` when the app can't connect any.

| Route | Request | Response |
| --- | --- | --- |
| `POST /api/computers/add` | `{}`. Shows a code for one more computer | `{ok}` |
| `POST /api/computers/stop` | `{}`. Takes the code away | `{ok}` |
| `POST /api/computers/remove` | `id` | `{ok}` |
| `POST /api/computers/limit` | `id`, `cores`, `memoryGB`: how much of it agents may use, 0 for all. That computer saves it, so it has to be connected | `{ok}` |
| `POST /api/computers/check` | `projectId`, `computerId`. An agent there looks again whether it can work on the project | `{ok}` |
| `POST /api/computers/join` | `address`, `code`. This computer then belongs to the one at the address | `{ok}`, or `503` when this computer's key can't be read or saved, like `add` |
| `POST /api/computers/drive` | `do`: `make` a drive of its own for the agents' copies on this computer, `no`, bring it `back`, go on `without` one that is missing, or `undo` it, also again when work was still going on there (`leaving`). Windows asks the operator, and `drive` in `ComputerNow` says how it goes on | `{ok}`, or `400` when that doesn't fit the drive's state |
| `POST /api/computers/leave` | `{}`. The main computer takes this one off its list, when it can be reached | `{ok}` |

- What a change did arrives as a `computers` event, and what is saved of it also as `settings.updated`.
- `ComputerNow`: `id`, `name`, `system` (`darwin`, `linux`, `windows`), `state`, `since` (of being away), `version` of the app there, `problem` (why it couldn't get the main computer's newer version), `accounts` (what `codex` and `claude` work with there: an e-mail address, `an API key` or `an account without a name`), `differ` (those of the two that work with another account there than here), `busy` (`processor` and `memory` in percent, once measured, `small` when it has less memory in all than a task takes, how many `cores` and `memoryGB` it has, `limits` with how many of those agents may use, 0 for all, and `agents`, the percent of the processor that the agents and everything they started use), `work` (`{project, who, doing, since?}[]`, names for the operator; trying out a project is work too) `trying` (the IDs of the projects it is trying out now) and `noServers` (the names of the MCP servers that, as they are set up now, didn't start there in the last hour) and `drive`, on a Windows PC that helps and has or could have a drive of its own for the agents' copies: its `root` (such as `W:\`), `gb` (how large it can get), `problem` (why the last change didn't work, only on that computer itself) and `state`: `offer`, `declined`, `asking` (Windows asks the operator, or does it), `on`, `missing`, `leaving` (only tasks that began before are on it) or `unused` (it can be taken away).
- `state` is `connected`, `connecting`, `away`, `outdated` (it has another version of the app), `account` (Codex or Claude works with another account there, so no work goes there), `drive` (its drive for the copies is missing, so no work goes there) or `removed` (only of `main`: it has removed this computer).
- When something doesn't work the answer is `400` with a sentence for the operator: a wrong code, one that doesn't work any more, nothing at the address, an address in another network, or another version.
- Removing a computer also removes its entries in `projectComputers` and `projectReadiness`.

## Updates

`GET /api/update` returns the last `UpdateStatus` without contacting GitHub. `POST /api/update/check` checks now. `state` is `off`, `unchecked`, `checking`, `current`, `available`, `development` or `failed`, with `current`, and when known `latest`, `url` (the release page), `notes`, `publishedAt`, `checkedAt` and `problem`. The app checks one minute after start and then every 12 hours while `checkUpdates` is on.

- `POST /api/update/install` puts the newest release, or on a computer that helps its main computer's version, in the app's place, `POST /api/update/hurry` doesn't wait for a good moment and has the agents end within three minutes, and `POST /api/update/cancel` stops the update until the new version is in place. All return the `UpdateStatus` at once.
- `install` in the status says how far it is: `step` is `downloading`, `waiting` (for a moment when none of the agents at work, named in `waitsFor`, is in the middle of something long, with `hurried` once they were told to end soon), `restarting` or `failed` (with a `problem` for the operator). There is no answer while the app restarts. Then `current` is the new version, on the same port, and the page loads itself again. If something else has taken the port meanwhile, the app opens the browser at another one. After a restart that failed, `current` is the old one and `install` has the `problem`.

## Attachments

- `POST /api/attachments`: multipart with `channelId` and `file`, at most 250 MB (`413` above). Returns `{ok, attachment}`.
- `GET /api/attachments?projectId=…&images=1&offset=…&limit=…` (default 50) returns `{attachments: ProjectFile[], total}` for a page of the project's Files tab, newest first: its pictures with `images=1`, otherwise its other files.
- `POST /api/messages/<id>/folder` shows the message's `folder` in the system's file manager. The app sets `folder` when it has put packed files into the project's `Finished` folder. `409` when it isn't there any more.
- `GET /api/messages/<id>/collection` sends the files of a message's `collection` as one zip archive. A collection is a selection of files from other messages that the lead sends to pass on; nothing is stored twice.
- `GET /api/attachments/<id>` serves the file inline, or as a download with `download=1` or for types that aren't safe to show. Parts of it can be asked for with `Range`, which browsers do for a `video` and `audio`.

## Skills

| Route | Request | Response |
| --- | --- | --- |
| `GET /api/skills` | | `{skills: SkillRow[]}` |
| `POST /api/skills/state` | `name`, `archived` | `{ok}` |
| `GET /api/skills/files?name=…` | | `{files: SkillFile[]}`, `SKILL.md` first, text up to 256 KB |
| `POST /api/skills/upload` | multipart: one skill's files, each field named by the file's path. A zip, a folder's files or one `SKILL.md`, at most 250 MB | `{ok}`, or `400` with the reason in plain words |
| `GET /api/skills/local-imports` | | `{localImports: LocalSkill[]}` from `~/.agents/skills`, `~/.codex/skills`, `~/.claude/skills` and plugin folders |
| `POST /api/skills/import` | `names` | `{ok}` |

A skill's name is its only identity: an upload or an import with an existing name replaces that skill. A skill row has `name`, `description`, `sourceLabel` (who wrote its current files), `archived`, `uses` (how often an agent was given it) and `command` (listed in the composer's `/` menu).

## MCP servers

| Route | Request | Response |
| --- | --- | --- |
| `GET /api/mcp/servers` | | `{servers: McpServer[]}` |
| `POST /api/mcp/servers` | `{mcpServers}` to add, or `{id, mcpServers}` with one entry to replace that server | `{servers}` |
| `GET /api/mcp/servers/tools?projectId=…&id=…` | | `{tools: {name, about?}[]}`: what the server has for agents, whatever was decided about it. The app starts the server for that, in the project's folder unless it got the server itself; `502` when it doesn't answer, `409` when it needs a sign-in first |
| `POST /api/mcp/servers/remove` | `id` | `{ok}` |
| `POST /api/mcp/servers/signin` | `id` | `{url}` for a browser sign-in, or `{flowId, userCode, verificationUri, expiresAt, installUrl}` for GitHub's device sign-in |
| `GET /api/mcp/servers/signin/status?flowId=…` | | `{status}` |
| `POST /api/mcp/servers/signin/cancel` | `flowId` | `{status}` |
| `GET /api/mcp/oauth/callback` | OAuth redirect | redirects to `/#settings` |
| `/api/mcp/proxy` | MCP over HTTP, `Authorization: Bearer <session token>` | for agents only |

- A server entry is `command` with `args` and `env`, or `url` (`http` or `https`, no user info, query or fragment) with `headers`. Names are 1–64 of `A–Z a–z 0–9 _ -`, unique ignoring case. Up to 64 servers, arguments and secrets. In place of a program, `command` can be a package (`npm:…`, `pypi:…`) or a repository with the server in its releases (`github:owner/repository`, `gitlab:…`, `forgejo:…`, also `@tag`). For a private repository `env` has the key as `REPOSITORY_KEY`; the server doesn't get that one. `command` and `args` expand only `$HOME`, `$PATH`, `$TMPDIR`, `$LANG` and `$LC_ALL` (or `${NAME}`) from the app's environment when the server starts; any other or unset variable stops it from starting. `env` and `headers` values are never expanded.
- On replace, an omitted secret keeps its value, a string replaces it, `null` removes it. Changing the command, arguments or URL needs every secret again and switches the server off in every project.
- Switching a server off for a role, replacing it or removing it also counts for the agents' open sessions, from their next call to it. A session never gets a server that was off when it opened. The decisions about a server's tools go with it, and with another command, other arguments or another URL.
- With `ask`, a call of a tool without a decision waits for the operator's answer to an `mcpTool` card, and the project's `status` is `waiting` meanwhile. A decision to never allow a tool also counts with `all`.
- A server with a `url` that is on for a project's workers also serves the project's agents on other computers. This computer makes the calls for them, so nothing about it has to be set up there.
- `McpServer` lists `envKeys` and `headerKeys`, never secret values, plus `transport` (`stdio`, `http`), `auth` (`none`, `static`, `oauth`), `signedIn`, `locked` and `installUrl`.
- When the credential store can't be read, these routes return `503` "MCP credentials are locked. Unlock your system credential store and reopen Slop Machine.". Sign-in errors are `422`.
- Sign-in `status` is `pending`, `signed_in`, `denied`, `expired`, `failed` or `canceled`. An unknown flow returns `404` "Sign-in request is no longer available.". `expiresAt` is UTC RFC 3339.

## Types

The full types are in `web/src/contract.ts`. The parts other code relies on:

- `Project.status`: `running`, `paused`, `waiting`, `blocked`, `done`. `Project.launch`: `{kind: open|run, label ("Open project", "Run project", or "Open" with the name of a file in `Finished`, "Open the folder" for a program of another system), command, running, url, system, mergedCheckSkipped}`; `command` is the exact start command of kind `run`, for the operator to read before running it. `label` says what the press does and shows on hover: the header's button is always **Open milestone result**. It is empty when the latest delivery has nothing to open, or only in a folder that has left the project, but the app from before still runs: **Stop app** (`/api/launch/stop`) stops it. `Project.folders` lists every repository of the project; the first is the main folder. `Project.rules` are the rules for all work on it (`{id, text}`), the oldest first. `warmFolders` are set by the lead only.
- `Channel.kind`: `shop`, `project`, `thread`.
- `Author.kind`: `operator`, `intake`, `lead`, `worker`, `tester`, `reviewer`, `app`.
- `Message.kind`: `text`, `app`, `plan`, `replan`, `question`, `delivery`, `check`. `detail` holds raw technical text behind a plain message. `action` marks a control or an answer to a card. The chat shows no message for a control or an answer with an `optionId`, which was pressed: the card or an app line says it. An answer without one was typed, and is shown.
- Cards:
  - `plan`: `rev`, `parts` (`id`, `title`, `status`, `detail`).
  - `replan`: `rev`, `kept`, `cancelled`, `added`. It comes only when a part was cancelled or added.
  - `question` (the app's, or an agent's own message; an emoji of the operator's or a reply answers an agent's): `question`, `setup` (what the operator does to set up what the Lead asks for: `text`, `server`, and `done` once the project can use that MCP server), `assumption`, `continuing`, `blocking`, `options`, `answered`, `answerMessageId`, `answerFiles` (that came with the answer), `folderPicker`, `waitingParts` (the parts that wait for the answer; none on a blocking question means all), on a start card `start` (`existing`, `adding`, `goal` (when it is done), `first`, `assuming`, `installs` and `programs`: what Start lets the app install, in words and by name; `question` is what the lead understood), `permission` (`kind`: `mcp`, `workerCommandsOutsideSandbox`, `useHomeFolder` and `fullAccess`, which set the access level to `medium`, `high` and `full`, `push`, `skillImport`, `program`, `folders`, `publishVersion`, and `mcpTool` for one call; `projectId`, plus `programs` with the names the app would install, `folders` with the protected ones that finished work has to go into, `serverId`, `role`, `serverRevision` for MCP, or `serverName`, `command`, `role` for a server that the yes adds, with `key` when it needs one: the variable for it and the page where the operator gets it, and for a call `serverId`, `role`, `tool`, `about` (what the server says of the tool) and `arguments` (a line for each, shortened, without secrets), and for a version `version`, `tag` (the Git object of its tag) and `folder`), `permissionGranted`, and on an operator-changes card `changes`: the files it asks about as `{path, state}`, where `state` is `modified`, `added`, `deleted`, `untracked`, `unmerged` or `pointer`.
  - `delivery`: `milestone`, `title`, `commit`, `folder`, `folders` (`id`, `name`, `path`, `commit`), `tryIt`, `check`.
  - `check`: `part`, `cmd`, `exit`, `ok`, `outputTail`, `treeId`.
- `Part.status`: `queued`, `running`, `merged`, `cancelled`, `blocked`. `Part.milestone` can be the one after the project's current one: its first parts begin early. In a multi-folder project `Part.folder` names the folder the part changes. `Part.provider`, `model` and `effort` are the planned ones until its worker starts, then the ones it runs on.
- `Milestone`: `name` is a few words for lists, `title` says what it delivers, `goal` when it is done.
- `Member`: `provider`, `model` and `effort` are those of its latest session. `computer` is the name of the computer it works on, when that isn't the main one. `Member.state`: `idle`, `running`, `waiting` (a worker between turns or not started), `offline` (finished). `worked` on a worker's `Member` and on a `Milestone` is how many seconds it took in the runs that ended, and `since` when the one that goes on began. `Milestone.state`: `done`, `current`, `next`.
- `InboxItem.kind`: `question`, `delivery`, `mention`. `seq` is the message's own, `from` who wrote it, and `answer` what the operator answered, absent before that and when the app closed the question.
- `ProviderUsage`: `windows` (`name`, `usedPct`, `resetsAt`), `reservePct`, `atReserve`, `fresh`, `observedAt`. A `settings.updated` event brings what changed in `Settings.providers` and `Settings.storage`.
- `SearchHit.kind`: a message kind, `file` or `commit`.
- `Effort`: `low`, `medium`, `high`, `xhigh`.

`contract.ts` also declares fields the server sends that the UI doesn't read: question `commitMessage`, `skillName` in a skill-import `permission`, and `version`, `tag` and `folder` in one to publish and `newProject` in one to make a project of a tool; delivery `changedFiles`; provider model `efforts`.

## Turn schemas

`contract/schemas` holds the JSON schemas Slop Machine sends to providers for structured replies. `embed.go` lists them. See `contract/schemas/README.md` for how to change one.

- **Intake**: `destinations`, one for each project the message is about, each with `route` (`new`, `existing`, `ask`, `answer`, `image`), `project_id`, `forward_text`, `name`, `folders`, `question` (`text`, `options`), `reply_md`, `image`.
- **LeadTurn**: `replies` (`text`, `to` with the names of the workers or connected leads it is for or empty for the operator, `detail`, which the chat shows folded, and `on`, the number of the message it answers or puts an emoji on), `answered` (the numbers of the cards the chat answered), `questions`, `rules_added` (new rules for all work on the project), `assumptions_changed` (new notes of the Lead's), `assumptions_dropped` (IDs of rules and notes that no longer hold), `plan`, `roadmap` (`requirements`, `milestones`), `review` (`milestone`, `revision`, `verdict`, `summary_md`, `launch`), `done`, `go_on` (stopped or paused work starts again), `pause` (`none`, or `pause` or `pause-now` as if the operator had pressed it), `waiting` (`part`, a stopped part, and `on`, the ID of the part, the number of the question or the connected lead it waits for), `start` (`understood_md`, `existing_md`, `adding_md`, `goal_md`, `first_md`, `assuming_md`, `folder`, `brief_md`, `requirements`, `milestones`). A question has `text`, `setup` (what the operator does to set up what the Lead needs), `options` (`label`, `detail`), `assumption`, `blocking` and `parts`. A plan has `milestone`, `revision`, `based_on_revision`, `parts`, `changes` (`keep`, whose parts the app adds to `parts`, and `cancel`) and `workspace` (warm folders). A part has `id`, `title`, `commit_title` (that of its commit and pull request, in a repository with a form for those), `goal`, `requirements`, `depends_on`, `check`, `model`, `effort`, `narrow`, `image`, `skills`, `needs` (`server`, `role`, and for a server that isn't there yet `command`, its package or release on GitHub with the version and the arguments, `key` as in a WorkerReport, and `what` it is), `access_needs` (`access`, `what`, and `program` for one the app installs), `folder`, `submodules`, `read_submodules`, `seed_folders`, `system`, `computer` (the name of the one that the operator asked for in the chat), `milestone` (the next one's number when the part begins early).
- **WorkerReport**: `status` (`done`, `blocked`), `summary` (for the lead, with the reason when it is blocked), `message` (for the chat), `blocker` (null, or what lets it go on: `access` and `what` it is for, `program`, a missing one that the app can install, `server`, one of the operator's MCP servers that it doesn't have, or with `command`, a package or a release on GitHub with its version, and `key`, the variable for a key and where the operator gets it, one for the app to add, `waits_for`, the worker or connected lead this one waits for, and `turn_here`, when it only waits for its turn at something on its computer), `attachments` (the pictures, when the app asked for one).
- **OperatorChanges**: the lead's judgment of the operator's uncommitted files: `commit`, `commit_message`, `ask`, `question`.
- **Tester**: `summary` (for the customer: what it tried, and what it could not try and why) and `needs` (a program the sandbox refused, or null).
- **Reviewer**: `tried` (for the Lead), `message` (for the worker, in the chat; null when there is nothing to fix), `detail` and `files` (paths in the part's folder, attached to the message).
- **Answer**: `answer`, the reply for `/status`, `/how`, `/why`, `/teach`, `/learn` and `/approved`, or to another project's lead; after `/learn` and `/approved` it can be empty. `request`, the question to the operator about a change that this lead asks for, otherwise empty.
