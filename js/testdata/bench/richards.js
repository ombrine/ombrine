// richards.js: OS task-scheduler simulation (tasks, packets, scheduler loop; method calls, property access). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 60;

const ID_IDLE = 0, ID_WORKER = 1, ID_HANDLER_A = 2, ID_HANDLER_B = 3, ID_DEVICE_A = 4, ID_DEVICE_B = 5;
const NUM_TASKS = 6;
const KIND_DEVICE = 0, KIND_WORK = 1;
const DATA_SIZE = 4;

// Task state bits.
const ST_RUNNING = 0, ST_HAS_PACKET = 1, ST_SUSPENDED = 2, ST_HELD = 4;

class Packet {
  constructor(link, owner, kind) {
    this.link = link;
    this.owner = owner;
    this.kind = kind;
    this.counter = 0;
    this.data = [0, 0, 0, 0];
  }
  appendTo(queue) {
    this.link = null;
    if (queue === null) return this;
    let p = queue;
    while (p.link !== null) p = p.link;
    p.link = this;
    return queue;
  }
}

class TaskRecord {
  constructor(sched, id, priority, queue, state, impl) {
    this.sched = sched;
    this.id = id;
    this.priority = priority;
    this.queue = queue;
    this.state = state;
    this.impl = impl;
    this.next = null;
  }
  isHeldOrSuspended() {
    return (this.state & ST_HELD) !== 0 || this.state === ST_SUSPENDED;
  }
  markHeld() { this.state |= ST_HELD; }
  markReleased() { this.state &= ~ST_HELD; }
  markSuspended() { this.state |= ST_SUSPENDED; }
  markRunnable() { this.state |= ST_HAS_PACKET; }
  // Deliver a packet; returns the task that should run next.
  receive(packet, current) {
    if (this.queue === null) {
      this.queue = packet;
      this.state |= ST_HAS_PACKET;
      if (this.priority > current.priority) return this;
    } else {
      this.queue = packet.appendTo(this.queue);
    }
    return current;
  }
  dispatch() {
    let pkt = null;
    if (this.state === (ST_SUSPENDED | ST_HAS_PACKET)) {
      pkt = this.queue;
      this.queue = pkt.link;
      this.state = this.queue === null ? ST_RUNNING : ST_HAS_PACKET;
    }
    return this.impl.step(this, pkt);
  }
}

class IdleTask {
  constructor(seed, count) { this.seed = seed; this.count = count; }
  step(rec, pkt) {
    const s = rec.sched;
    if (--this.count === 0) return s.holdCurrent();
    if ((this.seed & 1) === 0) {
      this.seed >>= 1;
      return s.release(ID_DEVICE_A);
    }
    this.seed = (this.seed >> 1) ^ 0xD008;
    return s.release(ID_DEVICE_B);
  }
}

class WorkerTask {
  constructor() { this.dest = ID_HANDLER_A; this.letter = 0; }
  step(rec, pkt) {
    const s = rec.sched;
    if (pkt === null) return s.suspendCurrent();
    this.dest = this.dest === ID_HANDLER_A ? ID_HANDLER_B : ID_HANDLER_A;
    pkt.owner = this.dest;
    pkt.counter = 0;
    for (let i = 0; i < DATA_SIZE; i++) {
      if (++this.letter > 26) this.letter = 1;
      pkt.data[i] = this.letter;
    }
    return s.queuePacket(pkt);
  }
}

class HandlerTask {
  constructor() { this.workQ = null; this.devQ = null; }
  step(rec, pkt) {
    const s = rec.sched;
    if (pkt !== null) {
      if (pkt.kind === KIND_WORK) this.workQ = pkt.appendTo(this.workQ);
      else this.devQ = pkt.appendTo(this.devQ);
    }
    if (this.workQ !== null) {
      const w = this.workQ;
      const n = w.counter;
      if (n < DATA_SIZE) {
        if (this.devQ !== null) {
          const d = this.devQ;
          this.devQ = d.link;
          d.counter = w.data[n];
          w.counter = n + 1;
          return s.queuePacket(d);
        }
      } else {
        this.workQ = w.link;
        return s.queuePacket(w);
      }
    }
    return s.waitCurrent();
  }
}

class DeviceTask {
  constructor() { this.pending = null; }
  step(rec, pkt) {
    const s = rec.sched;
    if (pkt === null) {
      if (this.pending === null) return s.waitCurrent();
      const p = this.pending;
      this.pending = null;
      return s.queuePacket(p);
    }
    this.pending = pkt;
    return s.holdCurrent();
  }
}

class Scheduler {
  constructor() {
    this.queueCount = 0;
    this.holdCount = 0;
    this.table = new Array(NUM_TASKS).fill(null);
    this.list = null;
    this.current = null;
    this.currentId = -1;
  }
  addTask(id, priority, queue, state, impl) {
    const rec = new TaskRecord(this, id, priority, queue, state, impl);
    rec.next = this.list;
    this.list = rec;
    this.table[id] = rec;
  }
  run() {
    this.current = this.list;
    while (this.current !== null) {
      if (this.current.isHeldOrSuspended()) {
        this.current = this.current.next;
      } else {
        this.currentId = this.current.id;
        this.current = this.current.dispatch();
      }
    }
  }
  release(id) {
    const t = this.table[id];
    if (t === null) return t;
    t.markReleased();
    return t.priority > this.current.priority ? t : this.current;
  }
  holdCurrent() {
    this.holdCount++;
    this.current.markHeld();
    return this.current.next;
  }
  suspendCurrent() {
    this.current.markSuspended();
    return this.current;
  }
  waitCurrent() { return this.suspendCurrent(); }
  queuePacket(pkt) {
    const t = this.table[pkt.owner];
    if (t === null) return t;
    this.queueCount++;
    pkt.link = null;
    pkt.owner = this.currentId;
    return t.receive(pkt, this.current);
  }
}

function runOnce(idleCount) {
  const s = new Scheduler();
  s.addTask(ID_IDLE, 0, null, ST_RUNNING, new IdleTask(1, idleCount));

  let q = new Packet(null, ID_WORKER, KIND_WORK);
  q = new Packet(q, ID_WORKER, KIND_WORK);
  s.addTask(ID_WORKER, 1000, q, ST_SUSPENDED | ST_HAS_PACKET, new WorkerTask());

  q = new Packet(null, ID_DEVICE_A, KIND_DEVICE);
  q = new Packet(q, ID_DEVICE_A, KIND_DEVICE);
  q = new Packet(q, ID_DEVICE_A, KIND_DEVICE);
  s.addTask(ID_HANDLER_A, 2000, q, ST_SUSPENDED | ST_HAS_PACKET, new HandlerTask());

  q = new Packet(null, ID_DEVICE_B, KIND_DEVICE);
  q = new Packet(q, ID_DEVICE_B, KIND_DEVICE);
  q = new Packet(q, ID_DEVICE_B, KIND_DEVICE);
  s.addTask(ID_HANDLER_B, 3000, q, ST_SUSPENDED | ST_HAS_PACKET, new HandlerTask());

  s.addTask(ID_DEVICE_A, 4000, null, ST_SUSPENDED, new DeviceTask());
  s.addTask(ID_DEVICE_B, 5000, null, ST_SUSPENDED, new DeviceTask());

  s.run();
  return [s.queueCount, s.holdCount];
}

let checksum = 0;
for (let i = 0; i < ITER; i++) {
  const [qc, hc] = runOnce(1000);
  checksum = (Math.imul(checksum, 31) + qc * 7 + hc) | 0;
}
const [q1, h1] = runOnce(1000);
const EXPECTED = "richards q=2322 h=928 sum=-1054285696";
const result = `richards q=${q1} h=${h1} sum=${checksum}`;
if (result !== EXPECTED) throw new Error("richards self-check failed: " + result);
result;
