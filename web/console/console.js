// The console: the control plane that serves this page, as its administrator
// sees it, and this tab as one of its machines. A tab that was opened with a
// join link is a machine and nothing else.
import { ControlPlane, Machine, load } from '../shared/cluster.js';

const $ = (id) => document.getElementById(id);
const here = location.origin;
const session = {
  get: (k) => { try { return sessionStorage.getItem(`uncontained-${k}`); } catch { return null; } },
  set: (k, v) => { try { if (v) sessionStorage.setItem(`uncontained-${k}`, v); else sessionStorage.removeItem(`uncontained-${k}`); } catch { /* private mode */ } },
};

let config = {};
let plane;
let token;
let member;
let shown; // the Run whose output is open

const show = (id, visible) => { $(id).hidden = !visible; };
const problem = (text) => { $('problem').textContent = text; };
const waiting = 'The control plane does not answer. Trying again.';

// --- this tab as a machine ---

async function become(link) {
  const url = new URL(link.replace(/^uncontained:\/\/join/, 'https://join'));
  const name = url.searchParams.get('name');
  // The control plane has other names too, but a page may only ask its own.
  url.searchParams.set('server', here);
  url.searchParams.delete('ca');
  const own = `uncontained://join${url.search}`;
  session.set('link', own);
  show('become', false);
  show('member', true);
  $('member-name').textContent = name;
  $('member-state').textContent = 'is starting.';
  const args = ['-state-dir', '/state', '-join-file', 'link'];
  member?.close();
  member = await Machine.start({ name, args, files: { link: own }, changed: (m) => {
    $('log').textContent = m.log.slice(-50).join('\n');
    $('log').scrollTop = $('log').scrollHeight;
    const joined = m.log.some((l) => l.includes(' registered: '));
    $('member-state').textContent = m.running ? (joined ? 'is a machine while this tab is open.' : 'is joining.') : 'has stopped.';
  } });
}

$('stop').addEventListener('click', () => {
  member?.close();
  member = null;
  session.set('link', '');
  show('member', false);
  show('become', Boolean(plane));
});

$('become').addEventListener('submit', async (e) => {
  e.preventDefault();
  problem('');
  const { code, out, err } = await plane.kubectl(['uncontained', 'join', $('tab-name').value]);
  if (code === 0) await become(out.trim());
  else problem(err);
});

// --- signing in ---

async function signIn(value) {
  problem('');
  let answer;
  for (let tries = 0; tries < 30; tries++) {
    answer = await fetch(`${here}/apis/uncontained.dev/v1alpha1/machines`, { headers: { Authorization: `Bearer ${value}` } });
    // A control plane that has just started answers 429 for a moment.
    if (answer.status !== 429 && answer.status < 500) break;
    problem('The control plane is starting.');
    await new Promise((resolve) => { setTimeout(resolve, 1000); });
  }
  problem('');
  if (!answer.ok) {
    session.set('token', '');
    show('sign-in', true);
    problem(answer.status === 401 ? 'The control plane does not know this token.' : `The control plane answered: HTTP ${answer.status}.`);
    return;
  }
  token = value;
  session.set('token', value);
  plane = await ControlPlane.open('console.wasm', { server: here, token, ca: config.ca });
  show('sign-in', false);
  show('leave', true);
  show('admin', true);
  show('become', !member);
  $('tab-name').value ||= `tab-${Math.random().toString(36).slice(2, 6)}`;
  await example();
  refresh();
}

$('sign-in').addEventListener('submit', (e) => {
  e.preventDefault();
  signIn($('token').value.trim()).catch((err) => problem(String(err)));
});
$('leave').addEventListener('click', () => { session.set('token', ''); location.reload(); });

// --- tables ---

// fill draws a table. A cell is a text, or [text, action] for a button; a
// table is drawn only when it has changed, so that buttons keep the focus.
function fill(id, head, rows, empty) {
  const table = $(id);
  const state = JSON.stringify([head, rows]);
  if (table.dataset.state === state) return;
  table.dataset.state = state;
  const line = (cells, tag) => {
    const tr = document.createElement('tr');
    tr.append(...cells.map((c) => {
      const cell = document.createElement(tag);
      if (Array.isArray(c)) {
        const button = Object.assign(document.createElement('button'), { type: 'button', className: 'plain', textContent: c[0] });
        button.setAttribute('aria-label', `${c[0]} ${c[2]}`);
        button.addEventListener('click', () => actions[c[1]](c[2]));
        cell.append(button);
      } else {
        cell.textContent = c ?? '';
        cell.classList.toggle('bad', ['No', 'Failed'].includes(c));
      }
      return cell;
    }));
    return tr;
  };
  table.replaceChildren(...(rows.length ? [line(head, 'th'), ...rows.map((r) => line(r, 'td'))] : [line([empty], 'td')]));
}

const condition = (m) => (m.status?.conditions ?? []).find((c) => c.type === 'Ready')?.status;

const actions = {
  output: (name) => { shown = name; refresh(); },
  delete: async (name) => { await plane.kubectl(['delete', 'program', name]); refresh(); },
};

let timer;
async function refresh() {
  clearTimeout(timer);
  const [machines, programs, runs] = await Promise.all(['machines', 'programs', 'runs'].map((t) => plane.json(t)));
  if (!machines || !programs || !runs) {
    problem(waiting);
  } else {
    if ($('problem').textContent === waiting) problem('');
    fill('machine-list', ['Name', 'System', 'Ready', 'Runs', 'Can run'], machines.map((m) => [
      m.metadata.name, m.status?.os ? `${m.status.os}/${m.status.arch}` : '', { True: 'Yes', False: 'No' }[condition(m)] ?? 'Has not joined',
      String(runs.filter((r) => r.spec.machineName === m.metadata.name && r.status?.phase === 'Running').length), (m.status?.capabilities ?? []).join(', '),
    ]), 'No machine has joined.');
    fill('program-list', ['Name', 'Runs', 'Running', 'Finished', ''], programs.map((p) => [
      p.metadata.name, ...['runs', 'running', 'finished'].map((k) => String(p.status?.[k] ?? 0)), ['Delete', 'delete', p.metadata.name],
    ]), 'There are no programs.');
    fill('run-list', ['Name', 'Machine', 'State', 'Has been on', ''], runs.map((r) => [
      r.metadata.name, r.spec.machineName, r.status?.phase ?? '', (r.status?.history ?? []).map((h) => h.machine).join(' → '), ['Output', 'output', r.metadata.name],
    ]), 'There are no runs.');
    const run = runs.find((r) => r.metadata.name === shown);
    show('output', Boolean(run));
    show('output-title', Boolean(run));
    $('output-title').textContent = `Last lines of ${shown}`;
    const text = (run?.status?.output ?? []).join('\n') || run?.status?.message || '';
    if ($('output').textContent !== text) $('output').textContent = text;
  }
  timer = setTimeout(refresh, 2000);
}

// --- joining another machine ---

$('add').addEventListener('submit', async (e) => {
  e.preventDefault();
  problem('');
  const name = $('add-name').value;
  const { code, out, err } = await plane.kubectl(['uncontained', 'join', name, '--server', config.server || here]);
  if (code !== 0) {
    problem(err);
    return;
  }
  const link = out.trim();
  const page = new URL(`${here}/console/`);
  const short = new URL(link.replace(/^uncontained:\/\/join/, 'https://join'));
  short.searchParams.delete('ca'); // a browser does not use it
  page.hash = `join${short.search}`;
  const qr = await plane.kubectl(['uncontained', 'qr', page.href]);
  $('join-file').textContent = `${name}.join`;
  $('join-link').textContent = link;
  $('join-command').textContent = `uncontained-agent -join-file ${name}.join`;
  $('join-url').href = page.href;
  $('join-qr').textContent = qr.out;
  show('joining', true);
  refresh();
});

// --- applying a program ---

async function example() {
  $('manifest').value = await (await fetch(`examples/${$('example').value}`)).text();
}

// The module of the example goes into a ConfigMap, as its manifest says.
async function module() {
  const configMaps = `${here}/api/v1/namespaces/default/configmaps`;
  const headers = { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' };
  if ((await fetch(`${configMaps}?fieldSelector=metadata.name%3Dprimes-wasm`, { headers }).then((r) => r.json())).items?.length) return;
  const bytes = new Uint8Array(await (await fetch('../shared/primes.wasm')).arrayBuffer());
  let text = '';
  for (let i = 0; i < bytes.length; i += 32768) text += String.fromCharCode(...bytes.subarray(i, i + 32768));
  const body = JSON.stringify({ apiVersion: 'v1', kind: 'ConfigMap', metadata: { name: 'primes-wasm' }, binaryData: { 'primes.wasm': btoa(text) } });
  const answer = await fetch(configMaps, { method: 'POST', headers, body });
  if (!answer.ok) throw new Error(`The module was not stored: HTTP ${answer.status}`);
}

$('example').addEventListener('change', example);
$('apply').addEventListener('submit', async (e) => {
  e.preventDefault();
  try {
    if ($('manifest').value.includes('primes-wasm')) await module();
    const { out, err } = await plane.kubectl(['apply', '-f', 'manifest'], { manifest: $('manifest').value });
    $('applied').textContent = err || out;
  } catch (err) {
    $('applied').textContent = String(err);
  }
  refresh();
});

// --- start ---

async function start() {
  const link = location.hash.startsWith('#join?') ? `uncontained://${location.hash.slice(1)}` : session.get('link');
  history.replaceState(null, '', location.pathname); // the link is a secret
  config = await (await fetch('config.json')).json();
  $('where').textContent = config.server || here;
  if (config.tokenHint) $('hint').textContent = `The token is in ${config.tokenHint}.`;
  load(new URL('../shared/agent.wasm', location.href).href).catch(() => {});
  if (link) await become(link);
  const saved = session.get('token');
  if (saved) await signIn(saved);
  else show('sign-in', !link);
  show('tab', true);
}
start().catch((err) => problem(String(err)));
