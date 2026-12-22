// raytrace.js: small recursive ray tracer (vector objects with methods, polymorphic shapes, lights, reflections). Written for browser-go; public domain / 0BSD
"use strict";
const ITER = 4;
const WIDTH = 64, HEIGHT = 48;
const MAX_DEPTH = 3;

class Vec {
  constructor(x, y, z) { this.x = x; this.y = y; this.z = z; }
  add(o) { return new Vec(this.x + o.x, this.y + o.y, this.z + o.z); }
  sub(o) { return new Vec(this.x - o.x, this.y - o.y, this.z - o.z); }
  scale(k) { return new Vec(this.x * k, this.y * k, this.z * k); }
  dot(o) { return this.x * o.x + this.y * o.y + this.z * o.z; }
  cross(o) {
    return new Vec(this.y * o.z - this.z * o.y, this.z * o.x - this.x * o.z, this.x * o.y - this.y * o.x);
  }
  get length() { return Math.sqrt(this.dot(this)); }
  normalize() {
    const len = this.length;
    return len === 0 ? this : this.scale(1 / len);
  }
}

class Color {
  constructor(r, g, b) { this.r = r; this.g = g; this.b = b; }
  add(o) { return new Color(this.r + o.r, this.g + o.g, this.b + o.b); }
  mul(o) { return new Color(this.r * o.r, this.g * o.g, this.b * o.b); }
  scale(k) { return new Color(this.r * k, this.g * k, this.b * k); }
  toByte(v) { return v <= 0 ? 0 : v >= 1 ? 255 : Math.floor(v * 255); }
  pack() { return (this.toByte(this.r) << 16) | (this.toByte(this.g) << 8) | this.toByte(this.b); }
}
Color.BLACK = new Color(0, 0, 0);
Color.WHITE = new Color(1, 1, 1);
Color.BACKGROUND = new Color(0.1, 0.15, 0.3);

class Ray {
  constructor(origin, dir) { this.origin = origin; this.dir = dir; }
  at(t) { return this.origin.add(this.dir.scale(t)); }
}

class Material {
  constructor(color, diffuse, specular, reflect) {
    this.color = color;
    this.diffuse = diffuse;
    this.specular = specular;
    this.reflect = reflect;
  }
  colorAt(point) { return this.color; }
}

class Checker extends Material {
  constructor(a, b, size) { super(a, 0.9, 0.2, 0.25); this.other = b; this.size = size; }
  colorAt(p) {
    const s = Math.floor(p.x / this.size) + Math.floor(p.z / this.size);
    return (s & 1) === 0 ? this.color : this.other;
  }
}

class Shape {
  constructor(material) { this.material = material; }
}

class Sphere extends Shape {
  constructor(center, radius, material) {
    super(material);
    this.center = center;
    this.radius2 = radius * radius;
  }
  intersect(ray) {
    const oc = ray.origin.sub(this.center);
    const b = oc.dot(ray.dir);
    const c = oc.dot(oc) - this.radius2;
    const disc = b * b - c;
    if (disc < 0) return Infinity;
    const sq = Math.sqrt(disc);
    let t = -b - sq;
    if (t > 1e-6) return t;
    t = -b + sq;
    return t > 1e-6 ? t : Infinity;
  }
  normalAt(p) { return p.sub(this.center).normalize(); }
}

class Plane extends Shape {
  constructor(normal, offset, material) {
    super(material);
    this.normal = normal.normalize();
    this.offset = offset;
  }
  intersect(ray) {
    const denom = this.normal.dot(ray.dir);
    if (Math.abs(denom) < 1e-9) return Infinity;
    const t = -(this.normal.dot(ray.origin) + this.offset) / denom;
    return t > 1e-6 ? t : Infinity;
  }
  normalAt() { return this.normal; }
}

class Light {
  constructor(pos, color) { this.pos = pos; this.color = color; }
}

class Camera {
  constructor(pos, lookAt) {
    this.pos = pos;
    this.forward = lookAt.sub(pos).normalize();
    this.right = this.forward.cross(new Vec(0, 1, 0)).normalize().scale(1.5);
    this.up = this.right.cross(this.forward).normalize().scale(1.5 * HEIGHT / WIDTH);
  }
  rayFor(px, py) {
    const sx = (px + 0.5) / WIDTH - 0.5;
    const sy = 0.5 - (py + 0.5) / HEIGHT;
    const dir = this.forward.add(this.right.scale(sx)).add(this.up.scale(sy)).normalize();
    return new Ray(this.pos, dir);
  }
}

// x^16 without Math.pow so results are bit-identical across engines.
function pow16(x) { x *= x; x *= x; x *= x; return x * x; }

class Scene {
  constructor() {
    this.shapes = [];
    this.lights = [];
    this.rays = 0;
  }
  closest(ray) {
    this.rays++;
    let best = Infinity, hit = null;
    for (const s of this.shapes) {
      const t = s.intersect(ray);
      if (t < best) { best = t; hit = s; }
    }
    return hit === null ? null : { shape: hit, t: best };
  }
  shadowed(point, light) {
    const toLight = light.pos.sub(point);
    const dist = toLight.length;
    const ray = new Ray(point, toLight.scale(1 / dist));
    for (const s of this.shapes) if (s.intersect(ray) < dist) return true;
    return false;
  }
  trace(ray, depth) {
    const hit = this.closest(ray);
    if (hit === null) return Color.BACKGROUND;
    const { shape, t } = hit;
    const m = shape.material;
    const p = ray.at(t);
    const n = shape.normalAt(p);
    const base = m.colorAt(p);
    let col = base.scale(0.1);
    const reflDir = ray.dir.sub(n.scale(2 * n.dot(ray.dir)));
    for (const light of this.lights) {
      if (this.shadowed(p, light)) continue;
      const l = light.pos.sub(p).normalize();
      const lambert = n.dot(l);
      if (lambert > 0) col = col.add(base.mul(light.color).scale(lambert * m.diffuse));
      const spec = reflDir.dot(l);
      if (spec > 0) col = col.add(light.color.scale(pow16(spec) * m.specular));
    }
    if (depth < MAX_DEPTH && m.reflect > 0) {
      const r = this.trace(new Ray(p, reflDir), depth + 1);
      col = col.scale(1 - m.reflect).add(r.scale(m.reflect));
    }
    return col;
  }
}

function buildScene() {
  const sc = new Scene();
  sc.shapes.push(new Plane(new Vec(0, 1, 0), 0, new Checker(Color.WHITE, new Color(0.2, 0.2, 0.2), 1)));
  sc.shapes.push(new Sphere(new Vec(0, 1, 0), 1, new Material(new Color(0.8, 0.2, 0.2), 0.7, 0.6, 0.3)));
  sc.shapes.push(new Sphere(new Vec(-2.2, 0.7, 1), 0.7, new Material(new Color(0.2, 0.8, 0.3), 0.8, 0.4, 0.2)));
  sc.shapes.push(new Sphere(new Vec(1.8, 0.5, 1.5), 0.5, new Material(new Color(0.3, 0.3, 0.9), 0.6, 0.9, 0.5)));
  sc.shapes.push(new Sphere(new Vec(0.6, 2.3, -1.5), 0.6, new Material(new Color(0.9, 0.9, 0.2), 0.9, 0.1, 0.0)));
  sc.lights.push(new Light(new Vec(-5, 6, 4), new Color(0.8, 0.8, 0.8)));
  sc.lights.push(new Light(new Vec(4, 4, 6), new Color(0.4, 0.35, 0.3)));
  return sc;
}

function render(scene, camera) {
  const pixels = new Array(WIDTH * HEIGHT);
  for (let y = 0; y < HEIGHT; y++) {
    for (let x = 0; x < WIDTH; x++) {
      pixels[y * WIDTH + x] = scene.trace(camera.rayFor(x, y), 0).pack();
    }
  }
  return pixels;
}

let checksum = 0, rays = 0, image = null;
for (let i = 0; i < ITER; i++) {
  const scene = buildScene();
  const camera = new Camera(new Vec(0.5 * i, 2.5, 7), new Vec(0, 1, 0));
  image = render(scene, camera);
  rays += scene.rays;
  for (let k = 0; k < image.length; k++) checksum = (Math.imul(checksum, 31) + image[k]) | 0;
}
const red = image.reduce((s, p) => s + (p >>> 16), 0);
const EXPECTED = "raytrace -900831787 rays=22469 red=195722";
const result = `raytrace ${checksum} rays=${rays} red=${red}`;
if (result !== EXPECTED) throw new Error("raytrace self-check failed: " + result);
result;
