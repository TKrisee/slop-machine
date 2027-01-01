// Mirror of contract/api.md. Update both when the API changes.
export type Provider = 'codex' | 'claude';
export type ProjectStatus = 'running' | 'paused' | 'waiting' | 'blocked' | 'done';
export interface User { id: string; name: string; initials: string }
export interface Project {
  id: string; name: string; color: 1; folder: string;
  /** An emoji, the URL of a picture, or the first letters of the name. */
  icon: string;
  status: ProjectStatus; statusText: string; milestone: { index: number; total: number; title: string } | null;
  rev: number;
  /** Cost profile override; absent or null follows Settings. */
  profile?: ProfileName | null;
  /** How to open the delivered app: open a file, or run a start command and open its local URL.
   * The label is empty when the latest delivery has none, but the app from before still runs. */
  launch?: { kind: 'open' | 'run'; label: string; running?: boolean; url?: string;
    /** The exact start command, only for `run`. Shown before the operator presses the button. */
    command?: string;
    /** The system of a program that the main computer can't start. Its folder opens instead. */
    system?: string;
    /** The lead chose no merged-code check for this multi-part delivery; every part passed its own check. */
    mergedCheckSkipped?: boolean };
  /** How many finished tasks and changes others made online the project's own folder doesn't have yet. */
  folderBehind?: number;
  /** Why delivered work isn't in the main branch online yet, with the pull request (markdown). Absent once it is, and without uploading. */
  notOnline?: string;
  /** Raw technical detail behind statusText (shown collapsed). */
  detail?: string;
  /** What each role may do with an MCP server, by server id. A missing server is off. */
  mcpServers?: Record<string, McpSwitch>;
  /** What agents may use on this computer. Each level adds to the one before; low is the default. */
  access: Access;
  /** Ignored folders the lead copies into each worker copy. Set by the lead only. */
  warmFolders?: WarmFolder[];
  /** Every repository of the project, the main folder first. */
  folders: ProjectFolder[];
  /** The rules for all work on the project, the oldest first. */
  rules: Rule[];
  /** The operator's push choice for this project; inherit follows Settings' allowPush. */
  push: ProjectPush;
  /** Effective: whether this project's finished tasks go online (read-only, from push and allowPush). */
  pushAllowed: boolean;
  /** Slop Machine created the main folder, so Remove deletes it; otherwise Remove puts it back to how it was when added. */
  createdFolder?: boolean;
  /** The local branch where Remove saves an added folder's state. */
  backupBranch: string;
}
/** What the operator decided for all work on a project. Every agent gets the rules with its work. */
export interface Rule { id: string; text: string }
/** The project only; also the operator's programs; also their sign-ins; everything, with nothing to protect their files. */
export type Access = 'low' | 'medium' | 'high' | 'full';
export type ProjectPush = 'inherit' | 'allowed' | 'denied';
export interface WarmFolder { path: string }
/** One git repository of a project. The first is the project's main folder. */
export interface ProjectFolder { id: string; name: string; path: string }
/** One folder's share of a milestone delivery: its local commit. */
export interface DeliveryFolder { id: string; name: string; path: string; commit: string }
/** The operator's project change (POST /api/project); omitted fields are kept. `mcpServers` replaces the whole map. */
export interface ProjectPatch { profile?: ProfileName | null; mcpServers?: Record<string, McpSwitch>; access?: Access; push?: ProjectPush }
/** ask: a card asks the operator before a tool is used that they haven't decided about. */
export type McpMode = 'off' | 'ask' | 'all';
export interface McpSwitch { lead: McpMode; worker: McpMode }
/** What the operator decided for good about a tool of an MCP server, by its id, for one role in a project. */
/** A tool of an MCP server, with what the server says of it. */
export interface McpTool { name: string; about?: string }
export interface ToolDecision { server: string; role: keyof McpSwitch; tool: string; allow: boolean }
/** GET /api/mcp/servers. Secret values never leave the engine: only their key names. */
export interface McpSignIn { url?: string; flowId?: string; userCode?: string; verificationUri?: string; expiresAt?: string; installUrl?: string }
export type McpSignInStatus = 'pending' | 'signed_in' | 'denied' | 'expired' | 'failed' | 'canceled';
export interface McpServer { id: string; name: string; transport: 'stdio' | 'http'; command?: string; args?: string[]; url?: string; envKeys?: string[]; headerKeys?: string[];
  /** How the app authenticates to it: nothing, fixed env/header secrets, or a browser sign-in started from Settings. */
  auth?: 'none' | 'static' | 'oauth'; signedIn?: boolean; locked?: boolean;
  /** Where the operator chooses which repos a pre-registered app (GitHub) may reach. */
  installUrl?: string }
export type ChannelKind = 'shop' | 'project' | 'thread';
export interface Channel {
  id: string; kind: ChannelKind; projectId?: string; partId?: string; title: string;
  unread: number; mentions: number; lastReadSeq: number;
}
export interface Author { kind: 'operator' | 'intake' | 'lead' | 'worker' | 'tester' | 'reviewer' | 'app'; id: string; name: string; provider?: Provider; model?: string }
export interface ReplyRef { messageId: string; authorName: string; authorKind: Author['kind']; excerpt: string; hasAttachment: boolean }
export interface Attachment {
  id: string; name: string; mime: string; size: number;
  kind: 'image' | 'video' | 'audio' | 'pdf' | 'csv' | 'text' | 'archive' | 'code' | 'other'; url: string;
}
export interface CheckSummary {
  cmd: string; exit: number | null; ok: boolean; outputTail?: string; treeId?: string;
}
export type Card =
  | { type: 'plan'; rev: number; parts: { id: string; title: string; status: Part['status']; detail: string }[] }
  | { type: 'replan'; rev: number; kept: string[]; cancelled: string[]; added: string[] }
  | { type: 'question'; question: string; assumption: string; continuing: string; blocking: boolean; options?: { id: string; label: string; detail: string }[]; answered?: string; answerMessageId?: string; answerFiles?: Attachment[]; folderPicker?: boolean;
      /** The project's start card: `question` is what the lead understood, and nothing is built before Start. */
      start?: { existing?: string; adding?: string; goal?: string; first: string; assuming: string; installs?: string; programs?: string };
      /** What the operator does, in order, to set up what the lead asks for. Done once the project can use the step's MCP server. */
      setup?: { text: string; server?: string | null; done?: boolean }[];
      /** The plan's parts that wait for the answer; none on a blocking question means all the work waits. */
      waitingParts?: string[];
      // A setting grant: only its two buttons answer it, never typed text. A skill import names the skill.
      permission?: { kind: string; projectId: string; serverId?: string; role?: string; serverRevision?: string; serverName?: string; command?: string; /** The variable for a key that the operator enters, and where they get it. */ key?: string; skillName?: string; programs?: string; folders?: string;
        /** A version to publish: its name, the Git object of its tag, and the project's folder it is of. */ version?: string; tag?: string; folder?: string;
        /** A tool to make a project of: its files are in `top`, all of them unless `files` names some, and `handover` is for the new project's lead. */
        newProject?: { title: string; what: string; top?: string; files?: string[]; handover: string };
        /** A call that an agent waits to make: the tool, what its server says of it, and the arguments, a line for each. */
        tool?: string; about?: string; arguments?: string }; permissionGranted?: boolean;
      /** An operator-changes card: the uncommitted files it asks about, with Git's state of each, and the lead's message for Commit them. */
      changes?: ChangedFile[]; commitMessage?: string }
  | { type: 'delivery'; milestone: number; title: string; commit: string; folder?: string; folders?: DeliveryFolder[]; tryIt: string[]; check?: CheckSummary;
      changedFiles?: string[]; mergedCheckSkipped?: boolean }
  | ({ type: 'check'; part: string } & CheckSummary);
/** Git's state of one of the operator's uncommitted files. */
export interface ChangedFile { path: string; state: 'modified' | 'added' | 'deleted' | 'untracked' | 'unmerged' | 'pointer' }
export type MessageKind = 'text' | 'app' | 'plan' | 'replan' | 'question' | 'delivery' | 'check';
/** An emoji on a message, by the agent it names or by the operator. */
export interface Reaction { emoji: string; by?: string }
export interface Message {
  id: string; clientId?: string; channelId: string; threadOf?: string; author: Author; at: string;
  kind: MessageKind; text: string; replyTo?: ReplyRef; ping: boolean; mentionsMe: boolean; attachments: Attachment[];
  /** Files of other messages, given here as one download (GET /api/messages/<id>/collection). */
  collection?: Attachment[];
  /** A folder on this computer that the message has a button for (POST /api/messages/<id>/folder). */
  folder?: string;
  card?: Card; edited?: { at: string; consumedBefore: boolean };
  deleted?: boolean; reactions: Reaction[];
  targetMemberId?: string; pinned?: boolean;
  /** The first row of a message of the operator's to several agents, on the rows for the others. Of another project's lead: the row in its chat. */
  copyOf?: string;
  /** Why the Lead answers the operator's message and not the agent it is for, in words that follow that agent's name. */
  instead?: string;
  /** A library skill the operator sent as `/skill` (applied by the target, or the lead when untagged). */
  skill?: string;
  /** The operator's message isn't handled yet: no agent has read it, or the app is still at the press. */
  waiting?: boolean;
  /** Raw technical detail behind a plain-language app message (shown collapsed). */
  detail?: string;
  /** Set on the echo of a control command such as /resume. */
  action?: { kind: string; sourceMessageId?: string; optionId?: string };
  seq?: number; projectChannelId?: string;
}
export interface Part {
  id: string; projectId: string; title: string; status: 'queued' | 'running' | 'merged' | 'cancelled' | 'blocked';
  worker?: string; provider?: Provider; model?: string; effort?: Effort; note?: string;
  /** Its number. Parts of the next milestone can begin early. */
  milestone?: number; checkCommand?: string; requirements?: string[]; skills?: string[]; worktree?: string;
  /** The folder the part changes, in a project with several folders. */
  folder?: string;
  /** The part, open question or milestone that a stopped part waits for. Its own milestone when it is ready. */
  waitsFor?: string;
}
/** What is being done in a chat, since when, and how many others are at work there. */
export interface Activity { text: string; since?: string; others?: number }
export interface Milestone { id: string; projectId: string; index: number; name?: string; title: string; /** When it is done. */ goal?: string; state: 'done' | 'current' | 'next' | 'dropped'; worked?: number; since?: string }
export interface Member { id: string; projectId: string; name: string; kind: 'lead' | 'worker' | 'tester' | 'reviewer'; provider: Provider; model: string; effort?: Effort; state: 'idle' | 'running' | 'waiting' | 'offline'; doing?: string;
  /** The name of the computer it works on, when that isn't the main one. */
  computer?: string;
  /** Seconds a worker took for its part in the runs that ended, and when the one that goes on began. */
  worked?: number; since?: string }
export interface InboxItem { id: string; projectId?: string; channelId: string; messageId: string; seq: number; kind: 'question' | 'delivery' | 'mention'; /** Who wrote it. */ from: string; title: string; preview: string; /** What the operator answered. */ answer?: string; at: string; unread: boolean; resolved: boolean }
export interface ProviderUsage { provider: Provider; windows: { name: string; usedPct: number; resetsAt?: string }[]; reservePct: number; atReserve: boolean; fresh: boolean;
  /** When the windows were last read; with fresh=false they are the last known values. */
  observedAt?: string }
export type Effort = 'low' | 'medium' | 'high' | 'xhigh';
/** How far a new installation is with beginning from a backup, and the backups in the folder, the latest first. */
export interface Beginning {
  folder: string; doing: '' | 'looking' | 'bringing' | 'starting'; problem: string;
  found: { id: string; made: string; projects: string[]; left: string[]; problem: string }[];
}
/** One folder level for the in-app folder browser. Hidden folders are left out. */
export interface FolderListing { path: string; parent?: string; home: string; dirs: { name: string; path: string }[] }
export type ProfileName = 'budget' | 'balanced' | 'all_in';
/** What the lead may choose under a cost profile. Models are `provider:model`. */
export interface CostProfile { models: string[]; maxEffort: Effort; leadEffort: Effort; /** Worker model for small edits (always low effort). */ cheapModel?: string;
  /** The model intake and the lead run on. Absent only when the profile has no eligible model. */ leadModel?: string;
  /** True when leadModel / cheapModel were chosen by the app rather than saved by the operator. */
  leadModelAuto?: boolean; cheapModelAuto?: boolean }
/** chatty: agents also post short progress messages; brief: only what matters. */
export type Chatter = 'chatty' | 'brief';
export interface Settings {
  switchWorkersOnLimit: boolean; /** Per provider: stop starting new turns when a window has less than this % left. */ reservePct: Record<Provider, number>;
  workerLimit: number; /** Each project's own worker limit, by id. Together never more than workerLimit; a project without one shares what is left. */ projectWorkers: Record<string, number>; notifications: 'mentions_deliveries' | 'off';
  startOnLogin: boolean; keepAwake: boolean;
  /** The system refuses to start the app by itself. */
  loginFails?: boolean;
  /** Why no agent can work on this computer now and what to do about it, with commands in backticks. */
  noAgents?: string;
  /** Write down everything the app and its agents do, for finding a fault. Default off. */
  debugLogs: boolean;
  /** This run was started with --debug, so it writes the logs either way. */
  debugFlag?: boolean;
  /** Look for newer releases on GitHub. This only tells the operator. Default on. */
  checkUpdates: boolean;
  /** "Upload finished work": each finished task goes into the main branch online, unless a project says otherwise. Default off. */
  allowPush: boolean;
  /** Where new projects go; the start card can change it. */
  projectsDir: string;
  /** App-wide cost profile; projects may override it. */
  profile: ProfileName;
  profiles: Record<ProfileName, CostProfile>;
  /** Free-space floor in GB; null or absent = automatic (20 GB, or a tenth of a large disk, but never more than a fifth). */
  freeFloorGB?: number | null;
  /** Preferred local port (default 47800); used from the next start. */
  port: number;
  /** Preferred port attempted when this run started. */
  startPort?: number;
  /** The port this run actually uses. */
  activePort?: number;
  /** The running build: a release tag such as v1.1.0, or "development build". */
  appVersion?: string;
  /** The Git commit the running build came from, when known. */
  appCommit?: string;
  /** How much the lead and workers talk in project chats (default chatty). */
  chatter: Chatter;
  providers: ProviderStatus[];
  /** The daily backups: the folder they go in ('' for none), when the last one there was begun, and what keeps it from being complete. */
  backup: { folder: string; made?: string; problem?: string; running?: boolean };
  /** When the backup was made that all this comes from, until the operator says that it goes on here. */
  fromBackup?: string;
  storage: { appDataGB: number; freeGB: number; freeFloorGB?: number; atFreeFloor?: boolean };
  /** What this computer is: the one with the projects, or one that belongs to it. Absent until the operator has chosen; one with projects is a main one. */
  role?: ComputerRole;
  /** The computers that belong to this one. */
  computers: Computer[];
  /** The one this computer belongs to. */
  mainComputer?: Computer;
  /** The one computer that does all of a project's tasks, by project: a computer's id, or `main`. A project without one runs wherever it can. */
  projectComputers: Record<string, string>;
  /** Whether a project can be worked on, by project and computer. Without an entry nobody has tried it there yet. */
  projectReadiness: Record<string, Record<string, Readiness>>;
  /** The decided tools of MCP servers, by project. */
  projectTools: Record<string, ToolDecision[]>;
  /** Pairs of projects, by id, whose leads can write to each other. */
  connectedProjects: [string, string][];
  /** What agents may use here while this computer belongs to another. */
  workAccess: Access;
}
export type ComputerRole = 'main' | 'helper';
export interface Computer { id: string; name: string; /** windows, darwin or linux. */ system: string; /** Where this computer reaches it, on the main computer of this one. */ address?: string }
/** What an agent on a computer found out about working on a project there. */
export interface Readiness { ready: boolean; /** What isn't there, in the agent's words. */ missing?: string; at: string }
/** How much of a computer the agents and what they start may use. 0 is all. */
export interface Limits { cores: number; memoryGB: number }
/** A computer and what it does at this moment. */
export interface ComputerNow extends Computer {
  state: 'connected' | 'connecting' | 'away' | 'outdated' | 'account' | 'drive' | 'removed'; /** Of being away. */ since?: string; version: string; /** Why it couldn't get this computer's version. */ problem?: string;
  /** The accounts that Codex and Claude work with there: an e-mail address, or words for one without. */
  accounts?: Partial<Record<Provider, string>>;
  /** The ones that work with another account there than here, in the state `account`. */
  differ?: Provider[];
  /** How much of it is in use, in percent. `small`: it has less memory in all than a task takes. */
  busy?: { processor: number; memory: number; small?: boolean; /** How many it has. */ cores: number; memoryGB: number; limits: Limits; /** Percent of the processor that agents and what they started use. */ agents: number };
  work?: { project: string; who: string; doing: string; since?: string }[];
  /** The projects, by id, that it is trying out now. */
  trying?: string[];
  /** The MCP servers, by name, that don't start there. */
  noServers?: string[];
  /** A drive of its own for the agents' copies, which it has or could have. */
  drive?: { state: 'offer' | 'declined' | 'asking' | 'on' | 'missing' | 'leaving' | 'unused'; root: string; gb: number; /** Why the last change didn't work. */ problem?: string };
}
export type DriveChange = 'make' | 'no' | 'back' | 'without' | 'undo';
export interface Computers {
  /** This one first; on a main computer the others follow. */
  computers: ComputerNow[];
  /** What to type on one more computer to add it. */
  adding?: { addresses: string[]; code: string; until: string };
  /** The computer that this one belongs to. */
  main?: ComputerNow;
}
export interface ProviderStatus {
  provider: Provider; installed: boolean; version: string; note: string;
  signInState: 'signed_in' | 'signed_out' | 'unknown'; /** That it works with, as in ComputerNow. */ account?: string;
  models?: { id: string; label: string; isDefault?: boolean; efforts?: string[] }[];
}
export type EditableSettings = Pick<Settings, 'switchWorkersOnLimit' | 'reservePct' | 'workerLimit' | 'projectWorkers' | 'notifications' | 'startOnLogin' | 'keepAwake' | 'debugLogs' | 'projectsDir' | 'profile' | 'freeFloorGB' | 'port' | 'chatter' | 'checkUpdates' | 'allowPush' | 'role' | 'workAccess' | 'projectComputers' | 'connectedProjects'>;
/** An empty `backupFolder` ends the daily backups. `goOn` starts the agents after beginning from a backup. In `projectWorkers`, 0 takes a project's own limit away. In `projectComputers`, an empty one lets the app choose. In `profiles`, an empty cheapModel or leadModel is automatic; an omitted field is kept. */
export type SettingsPatch = Partial<Omit<EditableSettings, 'reservePct'>> & { backupFolder?: string; goOn?: true; reservePct?: Partial<Record<Provider, number>>; profiles?: Partial<Record<ProfileName, Partial<CostProfile>>> };
export interface SearchHit {
  messageId: string; channelId: string; projectId?: string; threadOf?: string; kind: MessageKind | 'file' | 'commit';
  at: string; snippet: string; file?: string; commit?: string;
  /** The message whose number, such as #12, was searched for. */
  named?: boolean;
}
export interface SkillRow {
  name: string; description: string; archived: boolean;
  /** How often an agent was given it to work with. */
  uses: number;
  /** Who wrote its current files: the app, an upload, learning, a folder on this computer. */
  sourceLabel: string;
  /** Meant for the operator to send from the chat (`/name`); listed in the composer's / menu. */
  command: boolean;
}
export interface LocalSkill { name: string; sourceLabel: string; imported: boolean }
/** One file of a library skill, for the inline reader. */
export interface SkillFile { path: string; size: number; text?: string; binary?: boolean }
export type ControlAction = 'stop' | 'pause' | 'pause-now' | 'resume';
export type ProjectFile = Attachment & { messageId: string; channelId: string; at: string; authorName: string };
export const UPLOAD_MAX_BYTES = 250_000_000;
export const UPLOAD_MAX_FILES = 10;
export interface Snapshot {
  seq: number; me: User; projects: Project[]; channels: Channel[]; messages: Record<string, Message[]>;
  parts: Part[]; milestones: Milestone[]; members: Member[]; inbox: InboxItem[]; usage: ProviderUsage[]; settings: Settings;
  agentRuns?: boolean;
  agentProblem?: string;
  /** What is being done in each channel now (as in `activity` events). */
  activity: Record<string, Activity>;
  /** The operator's own emojis, most used first. */
  reactions: string[];
  /** The computers that work together; absent when the app can't connect any. */
  computers?: Computers;
}
export type EngineEvent =
  | { type: 'message.created' | 'message.updated'; data: Message }
  | { type: 'project.updated'; data: Project }
  | { type: 'channel.updated'; data: Channel }
  | { type: 'part.updated'; data: Part }
  | { type: 'milestone.updated'; data: Milestone }
  | { type: 'member.updated'; data: Member }
  | { type: 'inbox.updated'; data: InboxItem }
  | { type: 'settings.updated'; data: Settings }
  | { type: 'activity'; data: Activity & { channelId: string } }
  /** Unsequenced: the whole current usage list with the sign-ins, sent when a reading changes. */
  | { type: 'usage'; data: { usage: ProviderUsage[] } }
  /** Unsequenced: the computers as they are now, sent when something about them changes. */
  | { type: 'computers'; data: Computers }
  /** The page can't reach the app. A 'resync' follows once it can again. */
  | { type: 'resync' | 'away'; data: Record<string, never> };
export interface SendCommand { clientId: string; channelId: string; text: string; replyTo?: string; ping: boolean; attachmentIds: string[]; targetMemberIds: string[];
  /** Library skill name when the message is a `/skill` command; `text` is what follows it. */
  skill?: string }
/** The latest-release check shown under Settings → About. */
export interface UpdateStatus {
  /** off: checks switched off; development: built from source, so nothing is offered. */
  state: 'off' | 'unchecked' | 'checking' | 'current' | 'available' | 'development' | 'failed';
  current: string;
  latest?: string;
  /** The release page on GitHub, where the download lives. */
  url?: string;
  /** Release notes, Markdown. */
  notes?: string;
  publishedAt?: string;
  checkedAt?: string;
  problem?: string;
  /** Set after Update now, until the app has started again or the operator has cancelled. */
  install?: { step: 'downloading' | 'waiting' | 'restarting' | 'failed'; /** The agents still at work. */ waitsFor?: string[]; /** They have been told to end soon. */ hurried?: boolean; problem?: string };
}
/** The engine client; httpEngine is its only implementation. */
export type Engine = ReturnType<typeof import('./http-engine').httpEngine>;
