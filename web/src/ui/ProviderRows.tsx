import type { Provider, ProviderStatus } from '../contract';
import { SIGN_IN } from './computer-words';
import { byProviderName, providerName } from './providers';

/** Each provider's CLI on this computer, and whether it is signed in. `help` adds how to do that. */
export function ProviderRows({ providers, help }: { providers: ProviderStatus[]; help?: boolean }) {
  return <>{[...providers].sort((a, b) => byProviderName(a.provider, b.provider)).map(p => {
    const signed = p.signInState;
    return <div class="setting" key={p.provider}><div><b>{providerName(p.provider)} CLI</b>
      <p>{[p.installed ? `Installed, version ${p.version}.` : 'Not installed.', p.account && `Works with ${p.account}.`, p.note && `${p.note[0].toUpperCase()}${p.note.slice(1)}${/[.!?]$/.test(p.note) ? '' : '.'}`].filter(Boolean).join(' ')}</p>
      {help && signed === 'signed_out' && <p>Open a terminal, type <code>{SIGN_IN[p.provider as Provider][1]}</code> and sign in. This page shows it within a minute.</p>}</div>
      <span class={`pill ${!p.installed || signed === 'signed_out' ? 'bad' : signed === 'signed_in' ? 'ok' : ''}`}>{!p.installed ? 'Missing' : signed === 'signed_in' ? 'Signed in' : signed === 'signed_out' ? 'Signed out' : 'Unknown'}</span></div>;
  })}</>;
}
