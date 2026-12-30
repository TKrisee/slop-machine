import assert from 'node:assert/strict';
import { it } from 'node:test';
import { httpEngine } from '../http-engine.ts';

it('connects again from the last change when the app has gone silent', t => {
  const opened = [];
  t.mock.timers.enable({ apis: ['setInterval', 'Date'] });
  globalThis.EventSource = class extends EventTarget {
    constructor(url) { super(); this.url = url; opened.push(this); }
    close() { this.closed = true; }
    say(type, id = '') { this.dispatchEvent(Object.assign(new Event(type), { data: '{}', lastEventId: id })); }
  };
  globalThis.document = { querySelector: () => null };
  globalThis.fetch = async () => new Response('');
  t.after(() => { delete globalThis.EventSource; delete globalThis.document; delete globalThis.fetch; });

  const seen = [];
  const stop = httpEngine().subscribe(7, (seq, event) => seen.push(event.type === 'resync' ? 'everything again' : seq));
  opened[0].say('open');
  opened[0].say('message.created', '8');
  for (let i = 0; i < 8; i++) { t.mock.timers.tick(15_000); opened[0].say('keepalive'); }
  assert.equal(opened.length, 1); // a quiet project is no lost connection

  t.mock.timers.tick(45_000);
  assert.deepEqual(opened.map(c => [c.url, Boolean(c.closed)]), [['/api/events?since=7', true], ['/api/events?since=8', false]]);
  opened[1].say('message.updated', '9');
  assert.deepEqual(seen, [8, 9]);
  opened[1].say('open'); // the app may be another one by now, with what a backup had
  assert.deepEqual(seen, [8, 9, 'everything again']);

  stop();
  t.mock.timers.tick(90_000);
  assert.equal(opened.length, 2);
  assert.equal(opened[1].closed, true);
});

it('says when the app is gone, and goes on once it is back', t => {
  const opened = [];
  t.mock.timers.enable({ apis: ['setInterval', 'Date'], now: 1 });
  globalThis.EventSource = class extends EventTarget {
    static CLOSED = 2;
    readyState = 0;
    constructor() { super(); opened.push(this); }
    close() {}
  };
  globalThis.document = { querySelector: () => null };
  globalThis.fetch = async () => new Response('');
  t.after(() => { delete globalThis.EventSource; delete globalThis.document; delete globalThis.fetch; });

  const seen = [];
  const stop = httpEngine().subscribe(7, (_, event) => seen.push(event.type));
  opened[0].dispatchEvent(new Event('open'));
  opened[0].dispatchEvent(new Event('error')); // the browser tries again every few seconds
  t.mock.timers.tick(20_000);
  assert.deepEqual(seen, []); // an update takes as long
  opened[0].dispatchEvent(new Event('error'));
  t.mock.timers.tick(5000);
  assert.deepEqual(seen, ['away']);
  opened[0].dispatchEvent(new Event('open'));
  assert.deepEqual(seen, ['away', 'resync']);
  stop();

  seen.length = 0;
  const stopSilent = httpEngine().subscribe(7, (_, event) => seen.push(event.type));
  opened.at(-1).dispatchEvent(new Event('open'));
  for (let i = 0; i < 13; i++) t.mock.timers.tick(5000); // the connection is lost, and the browser doesn't say so
  assert.deepEqual([...new Set(seen)], ['away']);
  stopSilent();
});

it('signs the open page in again when the browser drops the cookie', async t => {
  let cookie = true, valid = true;
  const asked = [], opened = [];
  t.after(() => { delete globalThis.fetch; delete globalThis.location; delete globalThis.EventSource; });
  globalThis.location = { hash: '' };
  globalThis.fetch = async (url, init) => {
    asked.push(url);
    if (url === '/api/session') {
      if (valid && init.headers.Authorization === 'Bearer the-key') cookie = true;
      return Response.json({}, { status: cookie ? 200 : 401 });
    }
    if (!cookie) return Response.json({ error: 'You are signed out.' }, { status: 401 });
    return Response.json(url === '/api/snapshot' ? { seq: 3, sessionKey: 'the-key' } : { message: { id: 'sent' } });
  };
  globalThis.EventSource = class extends EventTarget {
    static CLOSED = 2;
    constructor() { super(); opened.push(this); }
    close() { this.readyState = 2; }
  };
  const engine = httpEngine();
  assert.deepEqual(await engine.snapshot(), { seq: 3 }); // the key goes no further

  cookie = false;
  assert.deepEqual(await engine.send({ text: 'hello' }), { id: 'sent' });
  assert.deepEqual(asked.splice(0), ['/api/snapshot', '/api/send', '/api/session', '/api/send']);

  cookie = false;
  let stop;
  const again = new Promise(resolve => { stop = engine.subscribe(3, (_, event) => resolve(event.type)); });
  opened[0].close();
  opened[0].dispatchEvent(new Event('error'));
  assert.equal(await again, 'resync');
  stop();
  assert.equal(cookie, true);

  cookie = valid = false; // the app has ended the sign-in itself
  await assert.rejects(engine.send({ text: 'hello' }), /You are signed out/);
});
