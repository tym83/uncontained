// The exercises of the lab. Each check reads the objects in the control plane
// (get is "kubectl get ... -o json") and returns what is still wrong, or
// nothing.

export const lead = 'Five exercises with uncontained: the Kubernetes API with machines, programs and runs, and without containers. The machines are real ones: each is the project\'s agent, compiled to WebAssembly, in this tab, and the programs run in it. The controller that places them is the project\'s own. The API server is a small one that keeps its objects in the memory of this page.';

const primes = (spec, name = 'primes') => `apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata:
  name: ${name}
spec:
${spec}`;

const module = `  wasm:
    configMap: {name: primes-wasm, key: primes.wasm}
`;

export const ready = (m) => m?.status?.conditions?.some((c) => c.type === 'Ready' && c.status === 'True') ?? false;

const named = (list, name) => (list ?? []).find((x) => x.metadata.name === name);

export const exercises = [
  {
    id: 'join',
    title: 'Make this tab a machine',
    goal: 'The control plane runs, but no computer has joined it. Join this browser tab as the first machine.',
    steps: [
      'See what the API has: `kubectl api-resources`. There are machines, programs and runs, and no pods, nodes or services.',
      'There is no machine yet: `kubectl get machines`',
      'Make a join link for a machine called tab-1 and keep it in a file: `kubectl uncontained join tab-1 > tab-1.join`. The link holds the address of the control plane and a token with which this machine can change only its own Machine and Lease.',
      'Start the agent with the link: `uncontained-agent -join-file tab-1.join`',
      'See what the tab says about itself: `kubectl get machines -o wide`. It can run WebAssembly, and it has no "exec", because a page cannot start processes.',
    ],
    done: 'The agent sends a heartbeat every few seconds, and as long as it does, the machine is Ready.',
    async check(get) {
      const machines = await get('machines');
      if (!machines.length) return 'There is no machine yet.';
      const joined = machines.filter((m) => m.status?.os === 'js');
      if (!joined.length) return `${machines[0].metadata.name} has a join link, but no agent has used it.`;
      return joined.some(ready) ? '' : `${joined[0].metadata.name} has joined and is not Ready now.`;
    },
  },
  {
    id: 'run',
    title: 'Run a program in the tab',
    goal: 'primes.yaml counts prime numbers without end. Make the program stop after five steps, and run it on tab-1.',
    machines: ['tab-1'],
    files: { 'primes.yaml': primes(`  restartPolicy: Never
${module}    env: [{name: PRIMES_STEPS, value: "0"}]
`) },
    steps: [
      'The program is a WebAssembly module in a ConfigMap. The variable PRIMES_STEPS says how many steps it makes, and 0 means no end. Change it in the editor.',
      'Apply the program: `kubectl apply -f primes.yaml`',
      'The controller makes one Run for each machine that can run it, and calls it after the program and the machine: `kubectl get runs -o wide`',
      'Read the last lines it printed: `kubectl uncontained output primes-tab-1`',
      'A Run keeps the settings that it was made with. If you applied the program too early, delete it and apply it again: `kubectl delete program primes`',
    ],
    done: 'The module ran in this tab. The agent copied its last lines and its exit code into the status of the Run.',
    async check(get) {
      const run = named(await get('runs'), 'primes-tab-1');
      if (!run) return 'There is no Run called primes-tab-1.';
      const steps = run.spec.wasm?.env?.find((e) => e.name === 'PRIMES_STEPS')?.value;
      if (steps !== '5') return `The Run was made with PRIMES_STEPS=${steps ?? ''}, and it should be 5.`;
      if (run.status?.phase !== 'Succeeded') return `The Run is ${run.status?.phase ?? 'not started'}. ${run.status?.message ?? ''}`;
      return run.status.output.some((l) => l.startsWith('step 5 on js/tab-1')) ? '' : 'The output has no fifth step from this tab.';
    },
  },
  {
    id: 'builds',
    title: 'One program, several builds',
    goal: 'report.yaml has a native build, a shell command, and no machine here can run it. Give the program a WebAssembly build as well, so that Linux machines keep using the native one and this tab gets the other.',
    machines: ['tab-1'],
    files: { 'report.yaml': primes(`  restartPolicy: Never
  platforms: [linux/amd64]
  variants:
  - os: linux
    command: [sh, -c, "echo this is $(uname -s)"]
`, 'report') },
    steps: [
      'Apply the program as it is: `kubectl apply -f report.yaml`',
      'It gets no Run, and nothing is wrong with it: `kubectl get programs`. The controller compares the platforms of the program with the capabilities of each machine: `kubectl get machine tab-1 -o yaml`',
      'Add the platform wasip1/wasm to the list in the editor. Then add the module under spec, next to variants, as in the previous exercise: `wasm: {configMap: {name: primes-wasm, key: primes.wasm}, env: [{name: PRIMES_STEPS, value: "3"}]}`',
      'Apply it again, and see in the column PLATFORM which build the machine got: `kubectl get runs -o wide`',
    ],
    done: 'A machine gets the best build it can run: a native one first, then one in a sandbox or a virtual machine, then WebAssembly.',
    async check(get) {
      const program = named(await get('programs'), 'report');
      if (!program) return 'There is no Program called report.';
      if (!program.spec.platforms?.includes('linux/amd64') || !program.spec.variants?.some((v) => v.os === 'linux')) return 'The program has lost its native build for Linux.';
      if (!program.spec.platforms.includes('wasip1/wasm')) return 'The platforms of the program do not have wasip1/wasm.';
      if (!program.spec.wasm) return 'The program says that it has a WebAssembly build, but there is no module in it.';
      const run = (await get('runs')).find((r) => r.spec.program === 'report');
      if (!run) return 'No machine has got a Run of the program yet.';
      if (run.spec.platform !== 'wasip1/wasm;wasm') return `The Run has the build ${run.spec.platform}.`;
      return ['Running', 'Succeeded'].includes(run.status?.phase) ? '' : `The Run is ${run.status?.phase}. ${run.status?.message ?? ''}`;
    },
  },
  {
    id: 'move',
    title: 'A machine goes away',
    goal: 'Two machines run in this tab. Start a count on one of them, switch that machine off without a warning, and see the count go on from where it was on the other.',
    machines: ['tab-1', 'tab-2'],
    files: { 'primes.yaml': primes(`  replicas: 1
  restartPolicy: Always
${module}  state:
    adapter: wasm-file
    intervalSeconds: 2
`) },
    steps: [
      'With replicas the program gets that many Runs, and the controller picks the machines: `kubectl apply -f primes.yaml`',
      'See where it runs, and wait until the column CHECKPOINT has a number: `kubectl get runs -o wide`. The agent saves the state of the program into the Run every two seconds.',
      'Switch that machine off with its button, or with a command: `kill tab-1`',
      'A machine here is not Ready after 12 seconds without a heartbeat. The default is 40. `kubectl get machines`',
      'The Run has moved: `kubectl get runs`. The first line it printed there says where it went on: `kubectl uncontained output primes-0`',
    ],
    done: 'The new machine got the last checkpoint from the control plane. What the program had done after that checkpoint was done again.',
    async check(get) {
      const run = named(await get('runs'), 'primes-0');
      if (!run) return 'There is no Run called primes-0.';
      const places = (run.status?.history ?? []).map((h) => h.machine);
      if (places.length < 2) return `The Run has been only on ${places[0] ?? 'no machine'}.`;
      const machines = await get('machines');
      if (machines.every(ready)) return 'Both machines are Ready, so nothing has gone away.';
      if (run.status.phase !== 'Running' || !ready(named(machines, run.status.machine))) return `The Run is ${run.status.phase} on ${run.status.machine}.`;
      const state = run.status.checkpoint?.data ? JSON.parse(atob(run.status.checkpoint.data)) : {};
      return (state.hops ?? []).length > 1 ? '' : 'The count has started again from the beginning, or its new checkpoint is not saved yet.';
    },
  },
  {
    id: 'drain',
    title: 'Empty a machine',
    goal: 'You need tab-1 for something else. Move all work off it while it stays a member, so that nothing new is placed on it and nothing is lost.',
    machines: ['tab-1', 'tab-2'],
    files: { 'primes.yaml': primes(`  replicas: 2
  restartPolicy: Always
${module}  state:
    adapter: wasm-file
    intervalSeconds: 2
`) },
    steps: [
      'Two Runs go to two machines: `kubectl apply -f primes.yaml`, then `kubectl get runs`',
      'You can move one by hand: `kubectl uncontained move primes-0 --to tab-2`. The old machine stops the program and saves its state, and the new one waits for that. But tab-1 stays open for new work.',
      'A Machine has the field spec.unschedulable. Set it on tab-1: `kubectl patch machine tab-1 -p \'{"spec": {"unschedulable": true}}\'`',
      'See who has the Runs now: `kubectl get runs`, and what they printed: `kubectl uncontained output primes-1`',
    ],
    done: 'Both Runs are on tab-2 with their state, and tab-1 is still Ready. Set the field to false, and new Runs can go there again.',
    async check(get) {
      const one = await get('machine', 'tab-1');
      if (!one || !ready(one)) return 'tab-1 is not Ready, and it should stay a member.';
      const runs = (await get('runs')).filter((r) => r.spec.program === 'primes');
      if (runs.length !== 2) return `The program has ${runs.length} Runs, and there should be 2.`;
      if (!one.spec?.unschedulable) return 'tab-1 still accepts new Runs.';
      const there = runs.find((r) => r.spec.machineName === 'tab-1');
      if (there) return `${there.metadata.name} is still on tab-1.`;
      const waiting = runs.find((r) => r.status?.phase !== 'Running' || r.status.machine !== 'tab-2');
      return waiting ? `${waiting.metadata.name} is not running on tab-2 yet.` : '';
    },
  },
];
