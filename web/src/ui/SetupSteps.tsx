import { useEffect, useState } from 'preact/hooks';
import type { Card, Engine, McpServer, Project } from '../contract';
import { fmt } from './format';
import { allowable, switchedOn } from './sources';

/** What the operator does to set up what the lead asks for. Once an MCP server that a step is for is there, one press lets the project use it. */
export function SetupSteps({ steps, engine, project, onChannel }: {
  steps: NonNullable<Extract<Card, { type: 'question' }>['setup']>; engine: Engine; project?: Project; onChannel: (s: string) => void;
}) {
  const [servers, setServers] = useState<McpServer[]>([]);
  const [sent, setSent] = useState('');
  const [problem, setProblem] = useState('');
  const waits = steps.some(step => step.server && !step.done);
  useEffect(() => {
    if (!waits) return;
    const load = () => void engine.mcpServers().then(setServers, () => undefined);
    load();
    window.addEventListener('focus', load); // back from signing in
    return () => window.removeEventListener('focus', load);
  }, [waits]);
  const press = (id: string) => {
    if (!project) return;
    setSent(id);
    setProblem('');
    engine.updateProject(project.id, { mcpServers: { ...project.mcpServers, [id]: switchedOn(project.mcpServers?.[id]) } })
      .catch(e => { setSent(''); setProblem(e instanceof Error ? e.message : 'Could not save'); });
  };
  const offered = project ? allowable(steps, servers) : [];
  const saving = offered.includes(sent); // until the step is done
  return <>
    <ol>{steps.map((step, i) => <li key={step.text} class={step.done ? 'done' : ''}>{fmt(step.text, onChannel)}{step.done && <b> ✓ Done</b>}
      {offered[i] && <div class="answer-row grant">
        <button type="button" class="btn" aria-busy={sent === offered[i]} disabled={saving} onClick={() => press(offered[i]!)}>{sent === offered[i] && <i class="spin"></i>}Allow</button>
        <span class="muted grant-hint">The agents can then work with <b>{servers.find(x => x.id === offered[i])?.name}</b> in your name. A card asks you before they use a tool you haven’t decided about.</span>
      </div>}</li>)}</ol>
    {problem && <p class="send-error">{problem}</p>}
  </>;
}
