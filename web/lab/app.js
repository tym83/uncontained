// The page of the lab: the exercises, the editor, the machines and the terminal.
import { load } from '../shared/cluster.js';
import { exercises, lead, ready } from './exercises.js';
import { Shell } from './shell.js';

const $ = (id) => document.getElementById(id);
const store = {
  key: 'uncontained-lab-done',
  done() {
    try { return JSON.parse(localStorage.getItem(this.key)) ?? []; } catch { return []; }
  },
  add(id) {
    try { localStorage.setItem(this.key, JSON.stringify([...new Set([...this.done(), id])])); } catch { /* private mode */ }
  },
};

let exercise;
let shell;
let busy = false;
let past = [];
let at = 0;

// --- the text of an exercise: `code` in it; a command can be put on the prompt ---

function rich(target, text) {
  target.replaceChildren(...text.split('`').map((part, i) => {
    if (i % 2 === 0) return document.createTextNode(part);
    const code = document.createElement('code');
    if (!new RegExp(`^(${shell.names().join('|')})\\s`).test(part)) {
      code.textContent = part;
      return code;
    }
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = part;
    button.title = 'Put it on the command line';
    button.addEventListener('click', () => { $('line').value = part; $('line').focus(); });
    code.append(button);
    return code;
  }));
}

// --- the terminal ---

function append(text, kind = '') {
  if (!text) return;
  const span = document.createElement('span');
  span.textContent = text;
  if (kind && kind !== 'out') span.className = kind;
  $('screen').append(span);
  $('screen').scrollTop = $('screen').scrollHeight;
}

function setBusy(value) {
  busy = value;
  for (const id of ['check', 'reset']) $(id).disabled = value;
  $('terminal').setAttribute('aria-busy', String(value));
}

async function enter(line) {
  if (busy || !line.trim()) return;
  setBusy(true);
  past.push(line);
  at = past.length;
  $('line').value = '';
  append(`$ ${line}\n`, 'typed');
  if (line.trim() === 'clear') $('screen').replaceChildren();
  try {
    const { code } = await shell.run(line, append);
    if (code !== 0) append(`(exit code ${code})\n`, 'dim');
  } catch (err) {
    append(`${err}\n`);
  }
  setBusy(false);
  $('verdict').textContent = '';
}

// complete finishes the word before the cursor: a command or a file.
function complete(value) {
  const words = value.split(' ');
  const last = words.pop();
  const names = words.length ? [...Object.keys(shell.files), ...shell.machines.map((m) => m.name)] : shell.names();
  const found = names.filter((n) => n.startsWith(last)).sort((a, b) => a.length - b.length);
  return last && found.length ? [...words, found[0]].join(' ') : value;
}

// --- the exercise ---

// show draws what a command may have changed: the files and the machines.
function show() {
  const names = Object.keys(shell.files);
  const open = $('file').value;
  $('files').hidden = names.length === 0;
  if (names.join() !== [...$('file').options].map((o) => o.value).join()) {
    $('file').replaceChildren(...names.map((n) => new Option(n, n)));
    if (names.includes(open)) $('file').value = open;
  }
  if ($('editor').value !== (shell.files[$('file').value] ?? '')) openFile();
  const rows = shell.machines.map(row);
  // Only when the list is another one: a new line in a log must not take the
  // focus from a button.
  if (rows.some((r, i) => r !== $('machines').children[i]) || rows.length !== $('machines').children.length) $('machines').replaceChildren(...rows);
}

// row is the line of a machine in the page, made once for each machine.
function row(m) {
  if (!m.row) {
    const make = (tag, className, textContent) => Object.assign(document.createElement(tag), { className, textContent });
    const button = make('button', 'plain', 'Switch off');
    button.type = 'button';
    button.setAttribute('aria-label', `Switch ${m.name} off`);
    button.addEventListener('click', () => enter(`kill ${m.name}`));
    m.row = document.createElement('li');
    m.row.append(make('span', 'name', m.name), make('span', 'log', ''), button);
  }
  const [name, log, button] = m.row.children;
  name.classList.toggle('off', !m.running);
  log.textContent = m.log.at(-1) ?? '';
  log.title = m.log.slice(-10).join('\n');
  button.hidden = !m.running;
  return m.row;
}

function openFile() {
  $('editor').value = shell.files[$('file').value] ?? '';
}

function showList() {
  const done = store.done();
  $('exercises').replaceChildren(...exercises.map((e, i) => {
    const button = document.createElement('button');
    button.type = 'button';
    button.textContent = `${i + 1}. ${e.title}`;
    button.classList.toggle('done', done.includes(e.id));
    if (done.includes(e.id)) button.setAttribute('aria-label', `${i + 1}. ${e.title}, done`);
    if (e === exercise) button.setAttribute('aria-current', 'step');
    button.addEventListener('click', () => { location.hash = e.id; $('title').focus(); });
    const item = document.createElement('li');
    item.append(button);
    return item;
  }));
}

async function begin() {
  exercise = exercises.find((e) => `#${e.id}` === location.hash) ?? exercises[0];
  shell?.close();
  delete document.body.dataset.ready;
  setBusy(true);
  const mine = exercise;
  const own = new Shell(exercise.files, () => { if (shell === own) show(); });
  shell = own;
  $('title').textContent = exercise.title;
  rich($('goal'), exercise.goal);
  $('steps').replaceChildren(...exercise.steps.map((s) => {
    const item = document.createElement('li');
    rich(item, s);
    return item;
  }));
  $('verdict').textContent = '';
  $('screen').replaceChildren();
  past = [];
  at = 0;
  showList();
  show();
  try {
    append('Starting a control plane…\n', 'dim');
    const [program] = await Promise.all([base64('../shared/primes.wasm'), load(new URL('../shared/agent.wasm', location.href).href)]);
    await own.open(program);
    for (const name of mine.machines ?? []) {
      append(`Starting the machine ${name}…\n`, 'dim');
      await own.run(`kubectl uncontained join ${name} > ${name}.join`);
      await own.run(`uncontained-agent -join-file ${name}.join`);
      while (shell === own && !ready(await own.plane.json('machine', name))) await pause(300);
    }
    if (shell !== own) {
      own.close();
      return;
    }
    $('screen').replaceChildren();
    append('kubectl and uncontained-agent work here. "help" lists the rest.\n', 'dim');
    document.body.dataset.ready = mine.id;
  } catch (err) {
    if (shell === own) append(`The lab could not start: ${err.message}\n`, 'err');
  }
  if (shell === own) setBusy(false);
}

const pause = (ms) => new Promise((done) => { setTimeout(done, ms); });

async function base64(url) {
  const response = await fetch(url);
  if (!response.ok) throw new Error(`${url}: HTTP ${response.status}`);
  const reader = new FileReader();
  reader.readAsDataURL(await response.blob());
  await new Promise((done, failed) => { reader.onload = done; reader.onerror = failed; });
  return reader.result.slice(reader.result.indexOf(',') + 1);
}

async function check() {
  if (busy) return;
  setBusy(true);
  const verdict = $('verdict');
  verdict.className = '';
  verdict.textContent = 'Checking…';
  let problem;
  try {
    problem = await exercise.check((...args) => shell.plane.json(...args));
  } catch (err) {
    problem = `The check itself failed: ${err.message}`;
  }
  verdict.className = problem ? 'bad' : 'ok';
  verdict.textContent = problem || `Done. ${exercise.done}`;
  if (!problem) {
    store.add(exercise.id);
    showList();
  }
  setBusy(false);
}

$('lead').textContent = lead;
$('prompt').addEventListener('submit', (e) => { e.preventDefault(); enter($('line').value); });
$('line').addEventListener('keydown', (e) => {
  if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
    e.preventDefault();
    at = Math.max(0, Math.min(past.length, at + (e.key === 'ArrowUp' ? -1 : 1)));
    $('line').value = past[at] ?? '';
  } else if (e.key === 'Tab' && !e.shiftKey && $('line').value) {
    const full = complete($('line').value);
    if (full !== $('line').value) {
      e.preventDefault();
      $('line').value = full;
    }
  }
});
$('screen').addEventListener('click', () => { if (!String(getSelection())) $('line').focus({ preventScroll: true }); });
$('file').addEventListener('change', openFile);
$('editor').addEventListener('input', () => { shell.files[$('file').value] = $('editor').value; });
$('check').addEventListener('click', check);
$('reset').addEventListener('click', begin);
window.addEventListener('hashchange', begin);
begin();
