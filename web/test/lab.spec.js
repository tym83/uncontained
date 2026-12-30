// Every check has to fail for the wrong answers and pass for the right one.
import { expect, test } from '@playwright/test';
import { Lab } from './lab.js';

let lab;
test.beforeEach(({ page }) => { lab = new Lab(page); });
test.afterEach(() => { expect(lab.problems).toEqual([]); });

test('join: the tab becomes a machine', async () => {
  await lab.open('join');
  await lab.fails(/no machine yet/);
  const resources = await lab.run('kubectl api-resources');
  expect(resources).toMatch(/machines .*uncontained.dev\/v1alpha1/);
  expect(resources).not.toMatch(/\npods|\nnodes|\nservices /);
  await lab.run('kubectl uncontained join tab-1 > tab-1.join');
  await lab.fails(/no agent has used it/);
  expect(await lab.run('uncontained-agent -join-file nothing')).toContain('(exit code 1)');
  await lab.run('uncontained-agent -join-file tab-1.join');
  await lab.passes();
  expect(await lab.run('kubectl get machines -o wide')).toMatch(/tab-1\s+js\s+wasm\s+True.*\["wasm"\]/);
  await lab.run('kill tab-1');
  await lab.until('kubectl get machines', /tab-1\s+js\s+wasm\s+False/);
  await lab.fails(/is not Ready now/);
});

test('run: the program ends after five steps', async () => {
  await lab.open('run');
  await lab.fails(/no Run called primes-tab-1/);
  await lab.run('kubectl apply -f primes.yaml');
  await lab.until('kubectl get runs', /primes-tab-1.*Running/);
  await lab.fails(/PRIMES_STEPS=0/);
  await lab.edit('primes.yaml', (t) => t.replace('value: "0"', 'value: "5"'));
  await lab.run('kubectl apply -f primes.yaml');
  await lab.fails(/PRIMES_STEPS=0/); // a Run keeps what it was made with
  await lab.run('kubectl delete program primes');
  await lab.until('kubectl get runs', /No resources found/);
  await lab.run('kubectl apply -f primes.yaml');
  await lab.until('kubectl get runs', /primes-tab-1.*Succeeded/);
  await lab.passes();
  expect(await lab.run('kubectl uncontained output primes-tab-1')).toContain('step 5 on js/tab-1: 9592 primes below 100002');
});

test('builds: the tab gets the WebAssembly build, Linux keeps its own', async () => {
  await lab.open('builds');
  await lab.fails(/no Program called report/);
  await lab.run('kubectl apply -f report.yaml');
  await lab.fails(/do not have wasip1/);
  const wasm = '  wasm: {configMap: {name: primes-wasm, key: primes.wasm}, env: [{name: PRIMES_STEPS, value: "3"}]}\n';
  await lab.edit('report.yaml', (t) => t.replace('[linux/amd64]', '[wasip1/wasm]') + wasm);
  await lab.run('kubectl apply -f report.yaml');
  await lab.fails(/lost its native build/);
  await lab.edit('report.yaml', (t) => t.replace('[wasip1/wasm]', '[linux/amd64, wasip1/wasm]').replace(wasm, ''));
  await lab.run('kubectl apply -f report.yaml');
  await lab.fails(/there is no module in it/);
  await lab.run('kubectl delete program report');
  await lab.edit('report.yaml', (t) => t + wasm);
  await lab.run('kubectl apply -f report.yaml');
  await lab.passes();
  expect(await lab.run('kubectl get runs -o wide')).toContain('wasip1/wasm;wasm');
});

test('move: the count goes on where the checkpoint was', async () => {
  await lab.open('move');
  await lab.fails(/no Run called primes-0/);
  await lab.run('kubectl apply -f primes.yaml');
  await lab.until('kubectl get run primes-0 -o yaml', /sequence: [2-9]/);
  await lab.fails(/only on tab-[12]/);
  const from = /primes-0\s+primes\s+(tab-[12])/.exec(await lab.run('kubectl get runs'))[1];
  const to = from === 'tab-1' ? 'tab-2' : 'tab-1';
  await lab.page.getByRole('button', { name: `Switch ${from} off` }).click();
  await lab.until('kubectl get runs', new RegExp(`${to}\\s+js\\s+Running`));
  await lab.passes();
  const out = await lab.run('kubectl uncontained output primes-0');
  expect(out).toMatch(new RegExp(`resumed at n=(?!2 )\\d+ with \\d+ primes; path js/${from} -> js/${to}`));
});

test('move: moving by hand is another thing', async () => {
  await lab.open('move');
  await lab.run('kubectl apply -f primes.yaml');
  await lab.until('kubectl get run primes-0 -o yaml', /sequence: [1-9]/);
  const from = /primes-0\s+primes\s+(tab-[12])/.exec(await lab.run('kubectl get runs'))[1];
  await lab.run(`kubectl uncontained move primes-0 --to ${from === 'tab-1' ? 'tab-2' : 'tab-1'}`);
  await lab.until('kubectl get run primes-0 -o yaml', /reason: moved from/);
  await lab.fails(/Both machines are Ready/);
});

test('drain: the work leaves, the machine stays', async () => {
  await lab.open('drain');
  await lab.fails(/0 Runs/);
  await lab.run('kubectl apply -f primes.yaml');
  await lab.until('kubectl get programs', /primes\s+2\s+2\s+2/);
  await lab.fails(/still accepts/);
  await lab.run("kubectl patch machine tab-1 -p '{\"spec\": {\"unschedulable\": true}}'");
  await lab.passes();
  await lab.run('kill tab-1');
  await lab.until('kubectl get machines', /tab-1\s+js\s+wasm\s+False/);
  await lab.fails(/should stay a member/);
});

test('the page works with a keyboard and on a phone', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 740 });
  await lab.open('join');
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(360);
  await page.getByRole('button', { name: 'kubectl get machines', exact: true }).focus();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('textbox', { name: 'Command' })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page.getByRole('log')).toContainText('No resources found');
  expect(await lab.run('kubectl get pods')).toContain('doesn\'t have a resource type "pods"');
  expect(await lab.run('nonsense')).toContain('command not found');
});
