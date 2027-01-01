import { useEffect, useRef, useState } from 'preact/hooks';
import type { Engine, Member, Project } from '../contract';
import { EmojiPicker } from './EmojiPicker';
import { projectDot } from './format';
import { plain } from './Markdown';
import { statusOf } from './plan';

export function ProjectIcon({ project }: { project: Project }) {
  const icon = project.icon;
  if (icon.startsWith('/api/')) return <div class="ic"><img src={icon} alt="" /></div>;
  return <div class={`ic ${/[\p{L}\p{N}]/u.test(icon) ? `c${project.color}` : 'sy'}`}>{icon}</div>;
}

/** How a project stands, with its dot. */
export function Status({ p, members }: { p: Project; members: Member[] }) {
  const text = statusOf(p, members);
  return <><span class={`dot ${projectDot(p.status)}`}></span> {plain(text)}{text === 'Pausing' && <span class="dots"><i>.</i><i>.</i><i>.</i></span>}</>;
}

/** The middle of a picture as a small square, so that any photo is quick to load as an icon. */
async function square(file: File) {
  const img = new Image(), side = 128;
  img.src = URL.createObjectURL(file);
  try {
    await img.decode();
    const canvas = document.createElement('canvas'), draw = canvas.getContext('2d')!;
    const scale = side / Math.min(img.naturalWidth, img.naturalHeight), w = img.naturalWidth * scale, h = img.naturalHeight * scale;
    canvas.width = canvas.height = side;
    draw.imageSmoothingQuality = 'high';
    draw.drawImage(img, (side - w) / 2, (side - h) / 2, w, h);
    const png = await new Promise<Blob | null>(done => canvas.toBlob(done, 'image/png'));
    return new File([png!], 'icon.png', { type: 'image/png' });
  } catch {
    throw new Error('This file can’t be opened as a picture.');
  } finally {
    URL.revokeObjectURL(img.src);
  }
}

/** Project settings: the name and the icon that the project has in the sidebar. */
export function ProjectLook({ engine, project, channelId }: { engine: Engine; project: Project; channelId: string }) {
  const [name, setName] = useState(project.name);
  const typed = useRef(project.name); // also between two renders
  const type = (text: string) => { typed.current = text; setName(text); };
  const [picker, setPicker] = useState<DOMRect | null>(null);
  const [problem, setProblem] = useState('');
  const file = useRef<HTMLInputElement>(null);
  useEffect(() => type(project.name), [project.name]);
  const change = async (save: () => Promise<void>) => {
    setPicker(null); setProblem('');
    try { await save(); } catch (error) { setProblem(error instanceof Error ? error.message : 'Could not save'); }
  };
  const setIcon = (icon: string) => change(() => engine.changeLook(project.id, { icon }));
  // Leaving the page saves what was typed too.
  const rename = useRef(() => {});
  rename.current = () => {
    const next = typed.current.trim();
    if (!next) type(project.name);
    else if (next !== project.name) void change(() => engine.changeLook(project.id, { name: next }));
  };
  useEffect(() => () => rename.current(), []);
  return <><div class="setting"><div><h2>Name and icon</h2><p>How the project appears in the sidebar. Its folder keeps its name.</p></div><span class="look">
    <button type="button" title="Change the icon" aria-label="Change the icon" aria-haspopup="dialog" aria-expanded={Boolean(picker)}
      onMouseDown={e => { if (picker) e.stopPropagation(); }}
      onClick={e => setPicker(picker ? null : e.currentTarget.getBoundingClientRect())}><ProjectIcon project={project} /></button>
    <input class="field" aria-label="Project name" maxLength={80} value={name} onInput={e => type(e.currentTarget.value)}
      onBlur={() => rename.current()} onKeyDown={e => {
        if (e.key === 'Enter') rename.current();
        else if (e.key === 'Escape' && typed.current !== project.name) { e.preventDefault(); type(project.name); }
      }} />
    <input ref={file} type="file" accept="image/*" hidden onChange={e => {
      const picked = e.currentTarget.files?.[0];
      e.currentTarget.value = '';
      if (picked) void change(async () => { await engine.changeLook(project.id, { icon: (await engine.upload(channelId, await square(picked))).url }); });
    }} />
    {picker && <EmojiPicker label="Choose an icon" anchor={picker} onClose={() => setPicker(null)} onPick={e => void setIcon(e)}>
      <div class="ep-more"><button type="button" class="btn" onClick={() => file.current?.click()}>Use a picture</button>
        <button type="button" class="btn" onClick={() => void setIcon('')}>Use letters</button></div>
    </EmojiPicker>}
  </span></div>
  {problem && <p class="send-error" role="alert">{problem}</p>}</>;
}
