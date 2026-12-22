// splay.js: top-down splay tree insert/find/remove with object payloads (allocation and GC pressure). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 20;
const TREE_SIZE = 4000;
const MODS_PER_ITER = 400;
const PAYLOAD_DEPTH = 4;

// xorshift32 PRNG, deterministic.
let seed = 0x2545F491;
function rand() {
  seed ^= seed << 13;
  seed ^= seed >>> 17;
  seed ^= seed << 5;
  return (seed >>> 0) / 4294967296;
}

class Node {
  constructor(key, value) {
    this.key = key;
    this.value = value;
    this.left = null;
    this.right = null;
  }
}

class SplayTree {
  constructor() { this.root = null; this.size = 0; }
  isEmpty() { return this.root === null; }

  // Top-down splay: brings the node with key (or its last visited neighbour) to the root.
  splay(key) {
    if (this.root === null) return;
    const header = new Node(0, null);
    let left = header, right = header;
    let t = this.root;
    for (;;) {
      if (key < t.key) {
        if (t.left === null) break;
        if (key < t.left.key) {
          const y = t.left; // rotate right
          t.left = y.right;
          y.right = t;
          t = y;
          if (t.left === null) break;
        }
        right.left = t; // link right
        right = t;
        t = t.left;
      } else if (key > t.key) {
        if (t.right === null) break;
        if (key > t.right.key) {
          const y = t.right; // rotate left
          t.right = y.left;
          y.left = t;
          t = y;
          if (t.right === null) break;
        }
        left.right = t; // link left
        left = t;
        t = t.right;
      } else {
        break;
      }
    }
    left.right = t.left;
    right.left = t.right;
    t.left = header.right;
    t.right = header.left;
    this.root = t;
  }

  insert(key, value) {
    if (this.root === null) {
      this.root = new Node(key, value);
      this.size++;
      return true;
    }
    this.splay(key);
    if (this.root.key === key) return false;
    const node = new Node(key, value);
    if (key > this.root.key) {
      node.left = this.root;
      node.right = this.root.right;
      this.root.right = null;
    } else {
      node.right = this.root;
      node.left = this.root.left;
      this.root.left = null;
    }
    this.root = node;
    this.size++;
    return true;
  }

  find(key) {
    if (this.root === null) return null;
    this.splay(key);
    return this.root.key === key ? this.root : null;
  }

  remove(key) {
    if (this.root === null) throw new Error("remove from empty tree");
    this.splay(key);
    if (this.root.key !== key) throw new Error("key not found: " + key);
    const removed = this.root;
    if (this.root.left === null) {
      this.root = this.root.right;
    } else {
      const r = this.root.right;
      this.root = this.root.left;
      this.splay(key); // max of left subtree becomes root
      this.root.right = r;
    }
    this.size--;
    return removed;
  }

  findMax(start) {
    let n = start === undefined ? this.root : start;
    if (n === null) return null;
    while (n.right !== null) n = n.right;
    return n;
  }

  // Smallest node with key greater than the given key.
  findGreaterThan(key) {
    if (this.root === null) return null;
    this.splay(key);
    if (this.root.key > key) return this.root;
    if (this.root.right === null) return null;
    let n = this.root.right;
    while (n.left !== null) n = n.left;
    return n;
  }

  // Iterative in-order walk.
  forEach(fn) {
    const stack = [];
    let n = this.root;
    while (n !== null || stack.length > 0) {
      while (n !== null) { stack.push(n); n = n.left; }
      n = stack.pop();
      fn(n);
      n = n.right;
    }
  }
}

function makePayload(depth, tag) {
  if (depth === 0) {
    return { array: [0, 1, 2, 3, 4, 5, 6, 7, 8, 9], label: "leaf-" + tag, weight: tag % 97 };
  }
  return {
    left: makePayload(depth - 1, tag * 2 + 1),
    right: makePayload(depth - 1, tag * 2 + 2),
    label: `node:${depth}:${tag}`,
  };
}

function payloadWeight(p) {
  if (p.array !== undefined) return p.weight + p.array.length + p.label.length;
  return payloadWeight(p.left) + payloadWeight(p.right) + p.label.length;
}

let counter = 0;
function freshKey(tree) {
  for (;;) {
    const k = Math.floor(rand() * 1e9);
    if (tree.find(k) === null) return k;
  }
}

function insertNew(tree) {
  const k = freshKey(tree);
  tree.insert(k, makePayload(PAYLOAD_DEPTH, counter++ & 1023));
  return k;
}

const tree = new SplayTree();
for (let i = 0; i < TREE_SIZE; i++) insertNew(tree);

let removedWeight = 0;
for (let it = 0; it < ITER; it++) {
  for (let m = 0; m < MODS_PER_ITER; m++) {
    const k = insertNew(tree);
    let victim = tree.findGreaterThan(k);
    if (victim === null) victim = tree.findMax();
    removedWeight += payloadWeight(tree.remove(victim.key).value);
  }
}

if (tree.size !== TREE_SIZE) throw new Error("size drift " + tree.size);
let prev = -1, count = 0, keyHash = 0, weight = 0;
tree.forEach((n) => {
  if (n.key <= prev) throw new Error("tree out of order");
  prev = n.key;
  count++;
  keyHash = (Math.imul(keyHash, 16777619) ^ n.key) | 0;
  weight += payloadWeight(n.value);
});
if (count !== TREE_SIZE) throw new Error("walk count " + count);

const EXPECTED = "splay n=4000 h=3955899 w=4949226 rw=9904710";
const result = `splay n=${count} h=${keyHash} w=${weight} rw=${removedWeight}`;
if (result !== EXPECTED) throw new Error("splay self-check failed: " + result);
result;
