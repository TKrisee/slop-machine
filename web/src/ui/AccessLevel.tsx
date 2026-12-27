import { useEffect, useRef, useState } from 'preact/hooks';
import type { Access } from '../contract';
import { intoView } from './into-view';
import { Select } from './Select';

const levels: Record<Access, { label: string; text: string }> = {
  low: { label: 'Low: the project only', text: '' }, // who shows it says what it means there
  medium: { label: 'Medium: also your programs', text: 'Agents can also start the programs on this computer and read your files. They can only change their own copy of the project.' },
  high: { label: 'High: also your sign-ins', text: 'Agents can also use your sign-ins and licences, through your home folder. They can only change their own copy of the project.' },
  full: { label: 'Full: everything, no protection', text: 'Nothing protects your files from the agents: a mistake can change or delete any of them.' },
};

/** A level in one word, such as "High". */
export const levelName = (access: Access) => levels[access].label.split(':')[0];

/** The choice of what agents may use, for a project or for what a computer does for another one. */
export function AccessLevel({ access, low, save }: {
  access: Access;
  /** What Low means here. */
  low: string;
  /** Says whether it was saved. */
  save: (level: Access) => Promise<boolean>;
}) {
  const [chosen, setChosen] = useState(access);
  const [sure, setSure] = useState(false); // Full waits for a second press
  const saved = useRef(access);
  saved.current = access;
  const queue = useRef(Promise.resolve()); // one after the other, so the last choice wins
  useEffect(() => { setChosen(access); setSure(false); }, [access]);
  const choose = (level: Access) => {
    setChosen(level); setSure(false);
    queue.current = queue.current.then(async () => { if (!await save(level)) setChosen(saved.current); });
  };
  return <>
    <div class="setting"><div><h2>Access level</h2>{!sure && <p>{chosen === 'low' ? low : levels[chosen].text}</p>}</div>
      <Select class="wide-select" label="Access level" value={sure ? 'full' : chosen}
        onChange={v => { if (v === 'full') setSure(chosen !== 'full'); else if (v === chosen) setSure(false); else choose(v as Access); }}
        options={Object.entries(levels).map(([value, { label }]) => ({ value, label }))} /></div>
    {sure && <div class="remove-confirm" role="alert" ref={intoView}>
      <p><b>Turn on Full access?</b> The agents' programs then run with all your rights on this computer. Nothing stops a mistake from changing or deleting any of your files, also outside the project. Choose it only on a computer that holds nothing you would miss.</p>
      <div class="answer-row"><button type="button" class="btn bad" onClick={() => choose('full')}>Turn on Full access</button>
        <button type="button" class="btn" onClick={() => setSure(false)}>Cancel</button></div>
    </div>}
  </>;
}
