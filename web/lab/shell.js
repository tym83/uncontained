// The lab's shell: kubectl, the agent, and a few commands around files.
import { ControlPlane, Machine } from '../shared/cluster.js';

const server = 'https://lab.example:6443';
// A machine is Ready for 12 seconds after a heartbeat here, and for 40 by
// default, so that nobody waits long for one that went away.
const pace = ['-state-dir', '/state', '-heartbeat', '3s', '-lease-duration', '12s'];

// split breaks a line into words. Quotes work as in sh; there are no pipes or
// substitutions, and "> file" is the only redirection.
export function split(line) {
  const words = [];
  let word = null;
  let quote = '';
  let target = null;
  const end = () => {
    if (word !== null && target === '') target = word;
    else if (word !== null) words.push(word);
    word = null;
  };
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    if (quote) {
      if (c === quote) quote = '';
      else word += c;
    } else if (c === '"' || c === "'") {
      quote = c;
      word ??= '';
    } else if (/\s/.test(c)) {
      end();
    } else if (c === '#' && word === null) {
      break;
    } else if (c === '>' && target === null) {
      end();
      target = '';
    } else if ('|<>&`;'.includes(c)) {
      throw new Error(`this shell has no "${c}"; run the commands one by one`);
    } else {
      word = (word ?? '') + c;
    }
  }
  if (quote) throw new Error(`a ${quote} is not closed`);
  end();
  if (target === '') throw new Error('name a file after ">"');
  return { words, target };
}

export class Shell {
  constructor(files, changed) {
    this.files = { ...files };
    this.machines = [];
    this.changed = changed;
  }

  // open starts a new control plane with the module of the examples in it.
  async open(program) {
    this.plane = await ControlPlane.open('lab.wasm', { server });
    const manifest = JSON.stringify({ apiVersion: 'v1', kind: 'ConfigMap', metadata: { name: 'primes-wasm' }, binaryData: { 'primes.wasm': program } });
    const { code, err } = await this.kubectl(['apply', '-f', 'module'], undefined, { module: manifest });
    if (code !== 0) throw new Error(err);
  }

  close() {
    for (const m of this.machines) m.close();
    this.plane?.close();
  }

  kubectl(args, print, files = this.files) { return this.plane.kubectl(args, files, print); }

  names() { return ['kubectl', 'uncontained-agent', 'kill', 'cat', 'ls', 'help', 'clear']; }

  // run runs a line and returns { code, out, err }.
  async run(line, print = () => {}) {
    let parsed;
    try {
      parsed = split(line);
    } catch (err) {
      print(`sh: ${err.message}\n`, 'err');
      return { code: 2, out: '', err: err.message };
    }
    const { words: [name, ...args], target } = parsed;
    if (!name) return { code: 0, out: '', err: '' };
    const show = (text, stream) => { if (target === null || stream === 'err') print(text, stream); };
    const result = await this.command(name, args, show);
    if (target !== null) {
      this.files[target] = result.out;
      this.changed();
    }
    return result;
  }

  async command(name, args, print) {
    const say = (code, text) => {
      const stream = code ? 'err' : 'out';
      print(text, stream);
      return { code, out: '', err: '', [stream]: text };
    };
    switch (name) {
      case 'kubectl':
        return this.kubectl(args, print);
      case 'uncontained-agent':
        return this.agent(args, say);
      case 'kill': {
        const machine = this.machines.find((m) => m.running && m.name === args[0]);
        if (!machine) return say(1, `kill: no machine ${args[0] ?? ''} is running in this tab\n`);
        machine.close();
        this.changed();
        return say(0, '');
      }
      case 'cat':
        for (const f of args) if (this.files[f] === undefined) return say(1, `cat: ${f}: No such file\n`);
        return say(0, args.map((f) => this.files[f]).join(''));
      case 'ls':
        return say(0, Object.keys(this.files).sort().map((f) => `${f}\n`).join(''));
      case 'help':
        return say(0, 'kubectl              for machines, programs and runs; "kubectl help" lists the commands\n'
          + 'uncontained-agent    makes this tab a machine: uncontained-agent -join-file <file>\n'
          + 'kill <machine>       switches a machine of this tab off, without a goodbye\n'
          + 'cat, ls, clear       a command can write to a file: kubectl ... > file\n');
      case 'clear':
        return say(0, '');
      default:
        return say(127, `sh: ${name}: command not found. Try "help".\n`);
    }
  }

  async agent(args, say) {
    const file = args[args.findIndex((a) => /^--?join-file$/.test(a)) + 1];
    const link = this.files[file];
    if (!args.length || link === undefined) return say(1, 'uncontained-agent: name a file with a join link: uncontained-agent -join-file <file>\n');
    const name = new URLSearchParams(link.split('?')[1] ?? '').get('name');
    if (!name) return say(1, `uncontained-agent: ${file} has no join link\n`);
    if (this.machines.some((m) => m.running && m.name === name)) return say(1, `uncontained-agent: ${name} is running already\n`);
    const machine = await Machine.start({ name, args: [...pace, ...args], files: { [file]: link }, plane: this.plane, changed: this.changed });
    this.machines = [...this.machines.filter((m) => m.name !== name), machine];
    this.changed();
    return say(0, `${name} runs in this tab, in the background\n`);
  }
}
