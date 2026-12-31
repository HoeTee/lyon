// Node 24+. State and action names mirror voice_brain.tla. Each action costs one beat.
const injectGeneration = process.argv.includes('--inject-fault');
const injectPolicy = process.argv.includes('--inject-fault=policy');
const initial = {
  phase: 'Idle', age: 0, gen: 0, receipt: 0, policy: 'Default', preparedPolicy: {}, log: [],
};
const generations = [1, 2];
const deadline = 3;

function* actions(t, online) {
  const { phase, gen, preparedPolicy, log } = t;
  if (phase === 'Idle') yield ['Detect', { phase: 'Detected' }];
  if (phase === 'Detected') {
    yield ['DirectAnswer', { phase: 'Direct', age: 0 }];
    if (online) yield ['DispatchAccepted', { phase: 'Accepted', gen: 1, receipt: 1, age: 0 }];
  }
  if (phase === 'Accepted' && t.receipt === gen) yield ['Promise', { phase: 'PromisedSearch' }];
  if (phase === 'PromisedSearch') yield ['BargeIn', { phase: 'Accepted' }];
  if (!gen) return;
  if (online && gen === 1) yield ['SteerAccepted', { phase: 'Accepted', gen: 2, receipt: 2 }];
  if (t.policy === 'Default') yield ['SetPolicy', { policy: 'Top1Sentence' }];
  for (const g of generations) {
    if (g > gen) continue;
    const draft = { preparedPolicy: { ...preparedPolicy, [g]: t.policy } };
    if (!preparedPolicy[g]) {
      yield [`Terminal(${g})`, draft];
    } else if (online && (injectGeneration || g === gen) && !log.some(entry => entry.g === g)) {
      if (!injectPolicy && preparedPolicy[g] !== t.policy) {
        yield [`Reprepare(${g})`, draft];
        continue;
      }
      const entry = { g, current: gen, required: t.policy, spoken: preparedPolicy[g] };
      yield [`Announce(${g})`, { phase: 'Announced', log: [...log, entry] }];
    }
  }
}

function advance(t) {
  if (t.phase !== 'Detected') return t;
  return t.age + 1 === deadline ? { ...t, phase: 'Recovery', age: 0 } : { ...t, age: t.age + 1 };
}

function* next({ online, turns }) {
  const aged = turns.map(advance);
  yield ['Tick', { online, turns: aged }];
  yield [online ? 'Disconnect' : 'Reconnect', { online: !online, turns: aged }];
  for (const [i, t] of turns.entries()) {
    for (const [name, patch] of actions(t, online)) {
      const updated = aged.slice();
      updated[i] = { ...t, ...patch };
      yield [`turn ${i + 1}: ${name}`, { online, turns: updated }];
    }
  }
}

function violation(t) {
  if (t.phase === 'PromisedSearch' && (!t.gen || t.receipt !== t.gen)) return 'Inv1 NoUngroundedPromise';
  if (new Set(t.log.map(e => e.g)).size !== t.log.length) return 'Inv2 AtMostOnceAnnouncement';
  if (t.log.some(e => e.g !== e.current)) return 'Inv3 NoStaleGenerationSpeech';
  if (t.log.some(e => e.required !== e.spoken)) return 'Inv4 SpeechPolicyRespected';
  if (t.phase === 'Detected' && t.age >= deadline) return 'Inv5 NoIndefiniteSilentStall';
}

const root = { online: true, turns: [initial, initial] };
const queue = [{ state: root, action: 'Init', parent: -1 }];
const seen = new Set([JSON.stringify(root)]);
for (let i = 0; i < queue.length; i++) {
  const { state } = queue[i];
  for (const t of state.turns) {
    const failure = violation(t);
    if (!failure) continue;
    const trace = [];
    for (let j = i; j >= 0; j = queue[j].parent) trace.unshift(queue[j].action);
    console.error(`FAIL ${failure}\n${trace.join(' -> ')}\n${JSON.stringify(t)}`);
    process.exit(1);
  }
  for (const [action, successor] of next(state)) {
    const key = JSON.stringify(successor);
    if (seen.has(key)) continue;
    seen.add(key);
    queue.push({ state: successor, action, parent: i });
  }
}
console.log(`PASS ${seen.size} reachable states, 0 violations`);
