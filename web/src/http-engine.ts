import type { Beginning, DriveChange, FolderListing, SkillFile, Attachment, ControlAction, EngineEvent, Limits, LocalSkill, McpServer, McpSignIn, McpSignInStatus, McpTool, Message, ProjectFile, ProjectPatch, SearchHit, SendCommand, SettingsPatch, SkillRow, Snapshot, ToolDecision, UpdateStatus } from './contract';

const eventTypes = [
  'message.created', 'message.updated', 'project.updated', 'channel.updated',
  'part.updated', 'milestone.updated', 'member.updated', 'inbox.updated',
  'settings.updated', 'activity', 'usage', 'computers',
] as const;

async function responseData<T>(response: Response): Promise<T> {
  if (!response.ok) {
    const body = await response.json().catch(() => null) as { error?: string } | null;
    throw new Error(body?.error || `Slop Machine request failed (${response.status})`);
  }
  return await response.json() as T;
}

/** Loads the page again, once nothing the operator writes or looks at gets lost by it. */
export function loadAgain() {
  const busy = () => document.querySelector('.viewer,.upchip') || [...document.querySelectorAll<HTMLInputElement>('textarea,input')].some(x => x.type !== 'checkbox' && x.value);
  setInterval(() => { if (!busy()) location.reload(); }, 1000);
}

/** After an update of the app an open page is the old one, which may not fit the app any more. */
async function renewPage() {
  const script = document.querySelector<HTMLScriptElement>('script[type="module"]')?.src;
  const page = await fetch('/').then(r => r.ok ? r.text() : '').catch(() => '');
  if (script && page && !page.includes(new URL(script).pathname)) loadAgain();
}

export function httpEngine() {
  let connected = false;
  let bootstrap: Promise<void> | undefined;
  // Signs this page in again when the browser drops the cookie. It stays in memory: on disk an agent's command could read it.
  let sessionKey = '';
  const exchange = (key: string) => fetch('/api/session', { method: 'POST', headers: { Authorization: `Bearer ${key}` } });
  async function establishSession(): Promise<void> {
    const fragment = new URLSearchParams(location.hash.slice(1));
    const token = fragment.get('t');
    if (!token) return;
    await exchange(token);
    // A refused token is left to the snapshot request: with a session cookie it still loads.
    fragment.delete('t');
    const remainder = fragment.toString();
    history.replaceState(null, '', location.pathname + location.search + (remainder ? `#${remainder}` : ''));
  }

  async function session() {
    bootstrap ??= establishSession().catch(error => { bootstrap = undefined; throw error; });
    await bootstrap;
  }

  async function signedIn<T extends { status: number }>(request: () => Promise<T>): Promise<T> {
    await session();
    const answer = await request();
    if (answer.status !== 401 || !sessionKey) return answer;
    await exchange(sessionKey);
    return request();
  }

  async function post<T>(endpoint: string, command: object): Promise<T> {
    return responseData<T>(await signedIn(() => fetch(endpoint, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(command),
    })));
  }

  /** A request whose answer says nothing more than that it worked. */
  async function command(endpoint: string, body: object = {}) {
    await post(endpoint, body);
  }

  async function get<T>(endpoint: string): Promise<T> {
    return responseData<T>(await signedIn(() => fetch(endpoint)));
  }

  async function uploadFile(endpoint: string, form: FormData, onProgress?: (fraction: number) => void): Promise<unknown> {
    // XMLHttpRequest because fetch has no upload progress. Same-origin cookie auth.
    const { status, responseText } = await signedIn(() => new Promise<XMLHttpRequest>((resolve, reject) => {
      const request = new XMLHttpRequest();
      request.open('POST', endpoint);
      request.upload.onprogress = event => { if (event.lengthComputable) onProgress?.(event.loaded / event.total); };
      request.onload = () => resolve(request);
      request.onerror = () => reject(new Error('Upload failed: the app is not reachable'));
      request.send(form);
    }));
    let body: { ok?: boolean; error?: string } | null = null;
    try { body = JSON.parse(responseText); } catch { /* handled below */ }
    if (status >= 200 && status < 300 && body) return body;
    throw new Error(body?.error || `Upload failed (${status})`);
  }

  return {
    async snapshot() {
      const { sessionKey: key, ...snapshot } = await get<Snapshot & { sessionKey: string }>('/api/snapshot');
      sessionKey = key;
      return snapshot;
    },
    subscribe(since: number, on: (seq: number, ev: EngineEvent) => void) {
      let connection: EventSource;
      let latest = since;
      let heard = 0;
      let resyncing = false;
      let opened = false;
      let lost = 0; // since when the app doesn't answer
      const resync = () => {
        if (resyncing) return;
        resyncing = true;
        connection.close();
        on(latest, { type: 'resync', data: {} });
      };
      const open = () => {
        heard = Date.now();
        connection = new EventSource(`/api/events?since=${latest}`);
        connection.addEventListener('keepalive', () => { heard = Date.now(); });
        connection.addEventListener('resync', resync);
        // Closed for good means refused, mostly for a dropped cookie. When the app can't be reached, the watch below tries.
        connection.addEventListener('error', event => {
          lost ||= Date.now();
          if ((event.target as EventSource).readyState === EventSource.CLOSED) void signedIn(() => fetch('/api/update')).then(resync, () => undefined);
        });
        connection.addEventListener('open', () => {
          if (connected) void renewPage();
          connected = true;
          if (opened || lost) resync(); // the app may have started again, with what a backup had
          opened = true;
        });
        for (const type of eventTypes) connection.addEventListener(type, raw => take(type, raw as MessageEvent<string>));
      };
      const take = (type: typeof eventTypes[number], event: MessageEvent<string>) => {
        heard = Date.now();
        if (type === 'activity' || type === 'usage' || type === 'computers') { // unsequenced: never moves the cursor
          try { on(latest, { type, data: JSON.parse(event.data) } as EngineEvent); } catch { /* the next reading replaces it */ }
          return;
        }
        const sequence = Number(event.lastEventId);
        if (!Number.isSafeInteger(sequence) || sequence < 1) return resync();
        if (sequence <= latest) return;
        if (sequence !== latest + 1) return resync();
        let data: EngineEvent['data'];
        try {
          data = JSON.parse(event.data) as EngineEvent['data'];
        } catch {
          return resync();
        }
        latest = sequence;
        on(sequence, { type, data } as EngineEvent);
      };
      open();
      // A browser can lose the connection without saying so, and then the page stands still. The app sends
      // something every 15 seconds, so after a longer silence the page connects again.
      const watch = setInterval(() => {
        if (lost && Date.now() - lost > 20_000) on(latest, { type: 'away', data: {} }); // longer than an update takes
        if (Date.now() - heard < 40_000) return;
        lost ||= Date.now();
        connection.close();
        open();
      }, 5000);
      return () => { clearInterval(watch); connection.close(); };
    },
    /** Tells the app that the operator is back at the page, so it sees at once what they did elsewhere. */
    returned: () => command('/api/returned'),
    backUp: () => command('/api/backup'),
    beginning: () => get<Beginning>('/api/backup/begin'),
    lookForBackups: (folder: string) => post<Beginning>('/api/backup/begin', { folder }),
    beginFrom: (id: string) => post<Beginning>('/api/backup/begin', { id }),
    async send(command: SendCommand) {
      return (await post<{ message: Message }>('/api/send', command)).message;
    },
    read: (channelId: string, seq: number) => command('/api/read', { channelId, seq }),
    edit: (messageId: string, text: string) => command('/api/edit', { messageId, text }),
    remove: (messageId: string) => command('/api/delete', { messageId }),
    react: (messageId: string, emoji: string, on: boolean) => command('/api/react', { messageId, emoji, on }),
    answer: (messageId: string, text?: string, optionId?: string, clientId: string = crypto.randomUUID()) => command('/api/answer', { messageId, clientId, text, optionId }),
    control: (projectId: string, action: ControlAction) => command('/api/control', { projectId, clientId: crypto.randomUUID(), action }),
    /** Open the delivered app (file or local server); stopLaunch ends a running one. */
    async launch(projectId: string) {
      return post<{ url?: string; running: boolean }>('/api/launch', { projectId });
    },
    stopLaunch: (projectId: string) => command('/api/launch/stop', { projectId }),
    /** Brings the finished tasks into the project's own folder. `files` are the operator's unsaved ones in the way, and
     * `programs` have the folder open, `protected` are write-protected folders that get something: nothing happened then. With anyway the protected ones are opened for it, and the files named before are put aside for the update and back after it. */
    async updateFolder(projectId: string, anyway: boolean, files: string[]) {
      return post<{ files?: string[]; programs?: string[]; protected?: string[]; note?: string }>('/api/project/folder', { projectId, anyway, files });
    },
    openFolder: (messageId: string) => command(`/api/messages/${messageId}/folder`),
    openInbox: (id: string) => command('/api/inbox', { id }),
    async search(q: string, projectId?: string, offset = 0) {
      const query = new URLSearchParams({ q, limit: '50' });
      if (projectId) query.set('projectId', projectId);
      if (offset) query.set('offset', String(offset));
      return get<{ hits: SearchHit[]; next?: number }>(`/api/search?${query}`);
    },
    async upload(channelId: string, file: File, onProgress?: (fraction: number) => void) {
      const form = new FormData();
      form.append('channelId', channelId);
      form.append('file', file);
      const body = await uploadFile('/api/attachments', form, onProgress) as { attachment: Attachment };
      return body.attachment;
    },
    updateSettings: (patch: SettingsPatch) => command('/api/settings', patch),
    /** Shows a code for one more computer. */
    addComputer: () => command('/api/computers/add'),
    stopAdding: () => command('/api/computers/stop'),
    removeComputer: (id: string) => command('/api/computers/remove', { id }),
    /** Says how much of a computer the agents may use. */
    limitComputer: (id: string, limits: Limits) => command('/api/computers/limit', { id, ...limits }),
    /** Has an agent there look again whether it can work on the project. */
    checkComputer: (projectId: string, computerId: string) => command('/api/computers/check', { projectId, computerId }),
    /** Makes this computer belong to the one at the address. */
    joinComputer: (address: string, code: string) => command('/api/computers/join', { address, code }),
    leaveComputer: () => command('/api/computers/leave'),
    /** Makes this computer's own drive for the agents' copies, or not, brings it back, or takes it away. */
    changeDrive: (what: DriveChange) => command('/api/computers/drive', { do: what }),
    /** The last release check, without contacting GitHub. */
    async updateStatus() {
      return get<UpdateStatus>('/api/update');
    },
    /** Ask GitHub for the latest release now. */
    async checkForUpdate() {
      return post<UpdateStatus>('/api/update/check', {});
    },
    /** Put the newest release in this one's place, once no agent is at work. */
    async installUpdate() {
      return post<UpdateStatus>('/api/update/install', {});
    },
    /** Have the agents that the update waits for end soon. */
    async hurryUpdate() {
      return post<UpdateStatus>('/api/update/hurry', {});
    },
    async cancelUpdate() {
      return post<UpdateStatus>('/api/update/cancel', {});
    },
    async skills() {
      return (await get<{ skills: SkillRow[] }>('/api/skills')).skills;
    },
    archiveSkill: (name: string, archived: boolean) => command('/api/skills/state', { name, archived }),
    async mcpServers() {
      return (await get<{ servers: McpServer[] }>('/api/mcp/servers')).servers ?? [];
    },
    /** What a server has for agents. The app starts it for that. */
    async mcpTools(projectId: string, id: string) {
      return (await get<{ tools: McpTool[] }>(`/api/mcp/servers/tools?projectId=${encodeURIComponent(projectId)}&id=${encodeURIComponent(id)}`)).tools;
    },
    /** Add servers from a standard `{ mcpServers: {...} }` object, or with `id`, replace that server (one entry).
     * On edit, secret keys left out keep their value, a string replaces it and null removes it. */
    saveMcpServers: (config: { mcpServers: Record<string, unknown> }, id?: string) => command('/api/mcp/servers', id ? { id, ...config } : config),
    removeMcpServer: (id: string) => command('/api/mcp/servers/remove', { id }),
    async mcpSignInStatus(flowId: string): Promise<{ status: McpSignInStatus }> {
      await session();
      const response = await fetch(`/api/mcp/servers/signin/status?flowId=${encodeURIComponent(flowId)}`);
      // The engine forgets a flow once it ends or restarts: the code no longer works.
      if (response.status === 404) return { status: 'expired' };
      return responseData<{ status: McpSignInStatus }>(response);
    },
    cancelMcpSignIn: (flowId: string) => command('/api/mcp/servers/signin/cancel', { flowId }),
    /** Starts the browser sign-in (or retries discovery) for a web server. Browser sign-in returns a url to open;
     * device sign-in (GitHub) returns a flow with a code the operator enters on the verification page. */
    async signInMcpServer(id: string) {
      return post<McpSignIn>('/api/mcp/servers/signin', { id });
    },
    /** Changes one rule. Without an id it is a new one, and without a text it goes. */
    changeRule: (projectId: string, id: string, text: string) => command('/api/project/rule', { projectId, id, text }),
    /** Decides about a tool for good. With null, what was decided is forgotten. */
    decideTool: (projectId: string, { server, role, tool }: ToolDecision, allow: boolean | null) => command('/api/project/tool', { projectId, server, role, tool, allow }),
    /** Gives the project another name or icon. An empty icon brings the letters of its name back. */
    changeLook: (projectId: string, look: { name?: string; icon?: string }) => command('/api/project/look', { projectId, ...look }),
    updateProject: (projectId: string, patch: ProjectPatch) => command('/api/project', { projectId, ...patch }),
    /** Stops the project and removes it from Slop Machine. An added folder's current state is kept on a local backup
     * branch, then the folder is put back to how it was when added. A folder Slop Machine created is deleted. */
    removeProject: (projectId: string) => command('/api/project/remove', { projectId }),
    /** Adds an existing git repository to a project; refused while a milestone runs or when another project owns it. */
    addProjectFolder: (projectId: string, path: string) => command('/api/project/folders', { projectId, path }),
    removeProjectFolder: (projectId: string, folderId: string) => command('/api/project/folders/remove', { projectId, folderId }),
    openDebugLogs: () => command('/api/debug/open'),
    quit: () => command('/api/quit'),
    /** Explicit operator action: the engine scans this computer's skill folders only when asked. */
    async scanLocalSkills() {
      return (await get<{ localImports: LocalSkill[] }>('/api/skills/local-imports')).localImports;
    },
    importSkills: (names: string[]) => command('/api/skills/import', { names }),
    /** Adds one skill from its files, each with its path: a zip, a folder or a SKILL.md. */
    async uploadSkill(files: [string, File][]) {
      const form = new FormData();
      for (const [path, file] of files) form.append(path, file);
      await uploadFile('/api/skills/upload', form);
    },
    async skillFiles(name: string) {
      return (await get<{ files: SkillFile[] }>(`/api/skills/files?name=${encodeURIComponent(name)}`)).files;
    },
    pin: (messageId: string, on: boolean) => command('/api/pin', { messageId, on }),
    markUnread: (messageId: string) => command('/api/unread', { messageId }),
    async history(channelId: string, opts: { before?: number; threadOf?: string; pinned?: boolean; limit?: number }) {
      const query = new URLSearchParams({ channel: channelId, limit: String(opts.limit ?? 100) });
      if (opts.before) query.set('before', String(opts.before));
      if (opts.threadOf) query.set('threadOf', opts.threadOf);
      if (opts.pinned) query.set('pinned', '1');
      return (await get<{ messages: Message[] }>(`/api/messages?${query}`)).messages;
    },
    /** The project's pictures or its other files, newest first. */
    async files(projectId: string, images: boolean, offset: number, limit: number) {
      const query = new URLSearchParams({ projectId, images: images ? '1' : '0', offset: String(offset), limit: String(limit) });
      return get<{ attachments: ProjectFile[]; total: number }>(`/api/attachments?${query}`);
    },
    /** Subfolders of a folder on this machine (default: the home folder), for the in-app folder browser. */
    async listFolders(path?: string) {
      return get<FolderListing>(`/api/folders${path ? `?path=${encodeURIComponent(path)}` : ''}`);
    },
  };
}
