import fs from 'node:fs';

const port = process.env.CAPY_CDP_PORT || '9234';
const email = (process.env.CAPY_EMAIL || '').trim();
const password = (process.env.CAPY_PASSWORD || '').trim();
const stateDir = process.env.CAPY_STATE_DIR || '/home/capy/.config/Capy';
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function waitFor(fn, timeoutMs, intervalMs = 500, label = 'condition') {
  const deadline = Date.now() + timeoutMs;
  let lastError;
  while (Date.now() < deadline) {
    try {
      const value = await fn();
      if (value) return value;
    } catch (error) {
      lastError = error;
    }
    await sleep(intervalMs);
  }
  const suffix = lastError ? `: ${lastError.message || lastError}` : '';
  throw new Error(`Timed out waiting for ${label}${suffix}`);
}

async function findPageTarget() {
  const response = await fetch(`http://127.0.0.1:${port}/json/list`, { signal: AbortSignal.timeout(3000) });
  const targets = await response.json();
  return targets.find((target) => target.type === 'page') || null;
}

async function loadWebSocket() {
  if (globalThis.WebSocket) return globalThis.WebSocket;
  for (const specifier of ['ws', '/usr/share/nodejs/ws/index.js']) {
    try {
      const mod = await import(specifier);
      const Impl = mod.default || mod.WebSocket || mod;
      if (typeof Impl === 'function') return Impl;
    } catch {
    }
  }
  throw new Error('No WebSocket implementation available (install node-ws or Node.js 22+)');
}

const page = await waitFor(findPageTarget, 90000, 1000, 'Capy client CDP target');
const WebSocketImpl = await loadWebSocket();
const ws = new WebSocketImpl(page.webSocketDebuggerUrl);
let nextId = 1;
const pending = new Map();
ws.addEventListener('message', (event) => {
  const raw = typeof event.data === 'string' ? event.data : Buffer.isBuffer(event.data) ? event.data.toString('utf8') : String(event.data);
  const message = JSON.parse(raw);
  if (message.id && pending.has(message.id)) {
    const { resolve, reject } = pending.get(message.id);
    pending.delete(message.id);
    if (message.error) reject(new Error(JSON.stringify(message.error)));
    else resolve(message.result);
  }
});
await new Promise((resolve, reject) => {
  ws.addEventListener('open', resolve, { once: true });
  ws.addEventListener('error', (event) => reject(new Error(event?.message || 'WebSocket connection failed')), { once: true });
});

function send(method, params = {}) {
  return new Promise((resolve, reject) => {
    const id = nextId++;
    pending.set(id, { resolve, reject });
    ws.send(JSON.stringify({ id, method, params }));
  });
}

async function evalJs(expression) {
  const result = await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true });
  return result.result?.value;
}

async function pageState() {
  return await evalJs('({ url: location.href, text: (document.body && document.body.innerText) || "" })');
}

function needsSignIn(state) {
  if (!state) return true;
  const text = state.text || '';
  if (text.includes('Sign in to Capy')) return true;
  if (state.url.includes('/sign-in')) return true;
  if (state.url.includes('/welcome') && /(^|\n)\s*Sign in\s*(\n|$)/.test(text)) return true;
  return false;
}

await send('Page.enable');
await send('Runtime.enable');

let state = await waitFor(async () => {
  const value = await pageState();
  return value && (value.url || value.text) ? value : null;
}, 60000, 500, 'Capy client page');

if (needsSignIn(state)) {
  if (!email || !password) {
    throw new Error('Capy device is signed out; set CAPY_EMAIL and CAPY_PASSWORD for the device service');
  }
  console.log(`Signing in Capy device as ${email}`);
  await evalJs(`(() => {
    const target = Array.from(document.querySelectorAll('button,a')).find((el) => (el.innerText || '').trim() === 'Sign in');
    if (target) target.click();
    return true;
  })()`);
  await waitFor(async () => await evalJs('!!document.querySelector("#sign-in-email")'), 30000, 300, 'email input');
  await evalJs('document.querySelector("#sign-in-email").focus()');
  await send('Input.insertText', { text: email });
  await evalJs('Array.from(document.querySelectorAll("button")).find((b) => b.type === "submit").click()');
  await waitFor(async () => await evalJs('!!document.querySelector("#sign-in-password")'), 30000, 300, 'password input');
  await evalJs('document.querySelector("#sign-in-password").focus()');
  await send('Input.insertText', { text: password });
  await evalJs('Array.from(document.querySelectorAll("button")).find((b) => b.type === "submit").click()');
  await waitFor(async () => {
    const next = await pageState();
    return next && !needsSignIn(next) && (next.url.includes('capy://app/') || next.text.length > 0);
  }, 90000, 500, 'signed-in Capy client');
  console.log('Capy device sign-in completed');
} else {
  console.log('Capy device already signed in');
}

let ready = false;
const enrollDeadline = Date.now() + 90000;
while (Date.now() < enrollDeadline) {
  if (fs.existsSync(`${stateDir}/device-credentials.json`) && fs.existsSync(`${stateDir}/device-ids.json`)) {
    ready = true;
    console.log('Capy device credentials are present');
    break;
  }
  await sleep(1000);
}
ws.close();
if (!ready) {
  throw new Error('Timed out waiting for Capy device credentials; check the client window and account status');
}
