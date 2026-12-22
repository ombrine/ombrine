// navier.js: 2D stable-fluids solver (diffuse/advect/project on Float64Array grids; numeric loops). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 4;
const N = 48;
const SOLVER_STEPS = 20;

class Fluid {
  constructor(n, dt, diff, visc) {
    this.n = n;
    this.w = n + 2;
    this.dt = dt;
    this.diff = diff;
    this.visc = visc;
    const size = this.w * this.w;
    this.u = new Float64Array(size);
    this.v = new Float64Array(size);
    this.uPrev = new Float64Array(size);
    this.vPrev = new Float64Array(size);
    this.dens = new Float64Array(size);
    this.densPrev = new Float64Array(size);
  }

  ix(i, j) { return i + this.w * j; }

  addSource(x, s) {
    const dt = this.dt;
    for (let i = 0; i < x.length; i++) x[i] += dt * s[i];
  }

  setBoundary(b, x) {
    const n = this.n, w = this.w;
    for (let i = 1; i <= n; i++) {
      x[i] = b === 2 ? -x[i + w] : x[i + w];
      x[i + (n + 1) * w] = b === 2 ? -x[i + n * w] : x[i + n * w];
      x[i * w] = b === 1 ? -x[1 + i * w] : x[1 + i * w];
      x[n + 1 + i * w] = b === 1 ? -x[n + i * w] : x[n + i * w];
    }
    const last = (n + 1) * w;
    x[0] = 0.5 * (x[1] + x[w]);
    x[last] = 0.5 * (x[1 + last] + x[n * w]);
    x[n + 1] = 0.5 * (x[n] + x[n + 1 + w]);
    x[n + 1 + last] = 0.5 * (x[n + last] + x[n + 1 + n * w]);
  }

  // Gauss-Seidel relaxation of (x - a * laplacian(x)) / c = x0.
  linearSolve(b, x, x0, a, c) {
    const n = this.n, w = this.w;
    const inv = 1 / c;
    if (a === 0 && c === 1) {
      for (let j = 1; j <= n; j++) {
        let k = j * w + 1;
        for (let i = 0; i < n; i++, k++) x[k] = x0[k];
      }
      this.setBoundary(b, x);
      return;
    }
    for (let step = 0; step < SOLVER_STEPS; step++) {
      for (let j = 1; j <= n; j++) {
        let k = j * w + 1;
        let left = x[k - 1];
        for (let i = 0; i < n; i++, k++) {
          const val = (x0[k] + a * (left + x[k + 1] + x[k - w] + x[k + w])) * inv;
          x[k] = val;
          left = val;
        }
      }
      this.setBoundary(b, x);
    }
  }

  diffuse(b, x, x0, rate) {
    const a = this.dt * rate * this.n * this.n;
    this.linearSolve(b, x, x0, a, 1 + 4 * a);
  }

  advect(b, d, d0, u, v) {
    const n = this.n, w = this.w;
    const dt0 = this.dt * n;
    for (let j = 1; j <= n; j++) {
      let k = j * w + 1;
      for (let i = 1; i <= n; i++, k++) {
        let x = i - dt0 * u[k];
        let y = j - dt0 * v[k];
        if (x < 0.5) x = 0.5;
        if (x > n + 0.5) x = n + 0.5;
        if (y < 0.5) y = 0.5;
        if (y > n + 0.5) y = n + 0.5;
        const i0 = Math.floor(x), j0 = Math.floor(y);
        const s1 = x - i0, s0 = 1 - s1, t1 = y - j0, t0 = 1 - t1;
        const r0 = j0 * w, r1 = r0 + w;
        d[k] = s0 * (t0 * d0[i0 + r0] + t1 * d0[i0 + r1]) +
               s1 * (t0 * d0[i0 + 1 + r0] + t1 * d0[i0 + 1 + r1]);
      }
    }
    this.setBoundary(b, d);
  }

  project(u, v, p, div) {
    const n = this.n, w = this.w;
    const h = -0.5 / n;
    for (let j = 1; j <= n; j++) {
      let k = j * w + 1;
      for (let i = 1; i <= n; i++, k++) {
        div[k] = h * (u[k + 1] - u[k - 1] + v[k + w] - v[k - w]);
        p[k] = 0;
      }
    }
    this.setBoundary(0, div);
    this.setBoundary(0, p);
    this.linearSolve(0, p, div, 1, 4);
    const s = 0.5 * n;
    for (let j = 1; j <= n; j++) {
      let k = j * w + 1;
      for (let i = 1; i <= n; i++, k++) {
        u[k] -= s * (p[k + 1] - p[k - 1]);
        v[k] -= s * (p[k + w] - p[k - w]);
      }
    }
    this.setBoundary(1, u);
    this.setBoundary(2, v);
  }

  densityStep() {
    this.addSource(this.dens, this.densPrev);
    let t = this.dens; this.dens = this.densPrev; this.densPrev = t;
    this.diffuse(0, this.dens, this.densPrev, this.diff);
    t = this.dens; this.dens = this.densPrev; this.densPrev = t;
    this.advect(0, this.dens, this.densPrev, this.u, this.v);
  }

  velocityStep() {
    this.addSource(this.u, this.uPrev);
    this.addSource(this.v, this.vPrev);
    let t = this.u; this.u = this.uPrev; this.uPrev = t;
    this.diffuse(1, this.u, this.uPrev, this.visc);
    t = this.v; this.v = this.vPrev; this.vPrev = t;
    this.diffuse(2, this.v, this.vPrev, this.visc);
    this.project(this.u, this.v, this.uPrev, this.vPrev);
    t = this.u; this.u = this.uPrev; this.uPrev = t;
    t = this.v; this.v = this.vPrev; this.vPrev = t;
    this.advect(1, this.u, this.uPrev, this.uPrev, this.vPrev);
    this.advect(2, this.v, this.vPrev, this.uPrev, this.vPrev);
    this.project(this.u, this.v, this.uPrev, this.vPrev);
  }

  // Inject density and a swirling force near the middle.
  inject(frame) {
    this.densPrev.fill(0);
    this.uPrev.fill(0);
    this.vPrev.fill(0);
    const c = this.n >> 1;
    for (let dj = -2; dj <= 2; dj++) {
      for (let di = -2; di <= 2; di++) {
        const k = this.ix(c + di, c + dj);
        this.densPrev[k] = 50;
        this.uPrev[k] = ((frame % 4) - 1.5) * 4;
        this.vPrev[k] = (((frame >> 2) % 4) - 1.5) * 4;
      }
    }
  }

  step(frame) {
    this.inject(frame);
    this.velocityStep();
    this.densityStep();
  }
}

const fluid = new Fluid(N, 0.1, 0.0001, 0.0001);
for (let f = 0; f < ITER; f++) fluid.step(f);

let densSum = 0, velSum = 0, peak = 0;
for (let i = 0; i < fluid.dens.length; i++) {
  densSum += fluid.dens[i];
  velSum += Math.abs(fluid.u[i]) + Math.abs(fluid.v[i]);
  if (fluid.dens[i] > peak) peak = fluid.dens[i];
}
const EXPECTED = "navier d=433277495 v=126801089 p=12.565504";
const result = `navier d=${Math.round(densSum * 1e6)} v=${Math.round(velSum * 1e6)} p=${peak.toFixed(6)}`;
if (result !== EXPECTED) throw new Error("navier self-check failed: " + result);
result;
