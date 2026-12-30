// What the tests do in the lab, the way a person would.
import { expect } from '@playwright/test';

export class Lab {
  constructor(page) {
    this.page = page;
    this.problems = [];
    page.on('pageerror', (err) => this.problems.push(String(err)));
    page.on('console', (message) => { if (message.type() === 'error') this.problems.push(message.text()); });
  }

  async open(id) {
    await this.page.goto(`./lab/#${id}`);
    await expect(this.page.locator('body')).toHaveAttribute('data-ready', id);
    await expect(this.page.getByRole('button', { name: 'Check' })).toBeEnabled();
  }

  // run types a command and returns what it printed.
  async run(line) {
    const screen = this.page.getByRole('log');
    const before = (await screen.textContent()).length;
    const input = this.page.getByRole('textbox', { name: 'Command' });
    await input.fill(line);
    await input.press('Enter');
    await expect(this.page.locator('#terminal')).toHaveAttribute('aria-busy', 'false');
    return (await screen.textContent()).slice(before);
  }

  // until repeats a command until its output matches, and returns that.
  async until(line, wanted) {
    let out;
    await expect.poll(async () => { out = await this.run(line); return out; }, { timeout: 60_000, intervals: [500] }).toMatch(wanted);
    return out;
  }

  async edit(file, change) {
    await this.page.getByLabel('File', { exact: true }).selectOption(file);
    const editor = this.page.getByRole('textbox', { name: 'Contents of the file' });
    const text = await editor.inputValue();
    const next = change(text);
    expect(next, `the edit of ${file} changes something`).not.toBe(text);
    await editor.fill(next);
  }

  async check() {
    await this.page.getByRole('button', { name: 'Check' }).click();
    await expect(this.page.getByRole('button', { name: 'Check' })).toBeEnabled();
    return this.page.getByRole('status').textContent();
  }

  async passes() { await expect.poll(() => this.check(), { timeout: 60_000, intervals: [1000] }).toMatch(/^Done\. /); }

  async fails(why) {
    const verdict = await this.check();
    expect(verdict).not.toMatch(/^Done\. |The check itself failed/);
    expect(verdict).toMatch(why);
  }
}
