import type { Project, Settings } from '../contract';
import { workerLimits } from './plan';
import { Select } from './Select';

/** A project's own worker limit. It offers only what the other projects leave of the limit for all. */
export function ProjectWorkers({ settings, project, save }: { settings: Settings; project: Project; save: (workers: Record<string, number>) => void }) {
  const { own, left, shared } = workerLimits(settings, project.id);
  return <Select class="sel-model wide-select" label={`Worker limit of ${project.name}`} value={String(own)}
    options={[{ value: '0', label: `Shared (${shared})` },
      ...Array.from({ length: own + left }, (_, i) => ({ value: String(i + 1), label: `${i + 1} ${i ? 'workers' : 'worker'}` }))]}
    onChange={v => save({ [project.id]: Number(v) })} />;
}
