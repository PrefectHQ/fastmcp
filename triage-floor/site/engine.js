// Shared rendering, borrowed from nate's newer work:
// gyatmo.space: one 64³ noise field read at several rotated scales, light that wraps past the terminator, a warm rim, and a damped spring where something lands.
// after-hours: lamps computed in the surface shader as pools of light (no real point lights), lit windows, and speed that eases in and out of every ride.
import * as T from "three";
import { RoundedBoxGeometry } from "three/addons/RoundedBoxGeometry.js";
export { T };
const { sin, cos, exp, min, max, abs, ceil, PI, hypot } = Math;
let seed = 937; const random = () => (seed = (seed * 16807) % 2147483647) / 2147483647;
const bytes = new Uint8Array(64 ** 3); for (let i = 0; i < bytes.length; i++) bytes[i] = random() * 256;
const field = new T.Data3DTexture(bytes, 64, 64, 64);
Object.assign(field, { format: T.RedFormat, wrapS: T.RepeatWrapping, wrapT: T.RepeatWrapping, wrapR: T.RepeatWrapping, magFilter: T.LinearFilter, minFilter: T.LinearMipmapLinearFilter, generateMipmaps: true, needsUpdate: true });
const LAMPS = 24;
export const U = { field: { value: field }, time: { value: 0 }, lampP: { value: Array.from({ length: LAMPS }, () => new T.Vector4(0, -99, 0, 0)) }, lampC: { value: Array.from({ length: LAMPS }, () => new T.Color(0, 0, 0)) }, rim: { value: new T.Color("#7fa8d8") }, ink: { value: 1 } };
export function setLamps(list) { for (let i = 0; i < LAMPS; i++) { const l = list[i]; U.lampP.value[i].set(...(l ? [l.x, l.y, l.z, l.k ?? 0.35] : [0, -99, 0, 9])); U.lampC.value[i].set(l ? l.c ?? "#ffb163" : "#000").multiplyScalar(l ? l.e ?? 1 : 0); } }
const NOISE = `uniform highp sampler3D field;uniform float time;uniform vec4 lampP[${LAMPS}];uniform vec3 lampC[${LAMPS}];uniform vec3 rim;varying vec3 vW;varying vec3 vO;varying vec3 vON;
float solid(vec3 p){return texture(field,p/64.).r;}
const mat3 turn=mat3(.36,.48,-.8,-.8,.60,0.,.48,.64,.60);`;
// opts.wood stretches the grain along x; opts.tile scores the ground into slabs that size; opts.atlas prints an instance's number on one face
export function paint({ rough = 0.82, grain = 1, wood = 0, tile = 0, atlas = null, face = "y", ...rest } = {}) {
  const m = new T.MeshStandardMaterial({ vertexColors: true, roughness: rough, metalness: 0, ...rest });
  m.onBeforeCompile = (s) => {
    Object.assign(s.uniforms, U, { atlas: { value: atlas } });
    s.vertexShader = s.vertexShader.replace("#include <common>", `#include <common>\nvarying vec3 vW;varying vec3 vO;varying vec3 vON;${atlas ? "attribute vec4 cell;varying vec4 vCell;" : ""}`)
      .replace("#include <project_vertex>", `#include <project_vertex>\nvec4 w4=vec4(transformed,1.);\n#ifdef USE_INSTANCING\nw4=instanceMatrix*w4;\n#endif\nvW=(modelMatrix*w4).xyz;vO=position;vON=normal;${atlas ? "vCell=cell;" : ""}`);
    s.fragmentShader = s.fragmentShader.replace("#include <common>", `#include <common>\n${NOISE}${atlas ? "uniform sampler2D atlas;uniform float ink;varying vec4 vCell;" : ""}`)
      .replace("#include <color_fragment>", `#include <color_fragment>
        vec3 q=${wood ? "vW*vec3(1.1,9.,9.)" : "vW*3."};vec3 a=turn*q,b=turn*a;
        float broad=solid(a*1.1),mid=solid(b*3.3),fine=solid(a*13.7),speck=solid(b*39.);
        diffuseColor.rgb*=1.+${grain.toFixed(2)}*(.30*(broad-.5)+.20*(mid-.5)+.17*(fine-.5)+.12*(speck-.5));
        ${tile ? `{vec2 g=vW.xz/${tile.toFixed(2)},f=fwidth(g),e=abs(fract(g-.5)-.5);vec2 c=floor(g);float tint=fract(sin(dot(c,vec2(12.9,78.2)))*43758.5);
        float seam=1.-min(smoothstep(.006,.014+f.x,e.x),smoothstep(.006,.014+f.y,e.y));diffuseColor.rgb*=(.93+.14*tint)*(1.-.42*seam);}` : ""}
        ${atlas ? `{vec2 fuv=${face === "y" ? "vec2(vO.x,-vO.z)" : "vec2(vO.x,vO.y)"};float on=step(.9,${face === "y" ? "vON.y" : "vON.z"});
        vec2 c=(fuv+.5);vec2 uvA=(vCell.xy+vec2(c.x,1.-c.y))*vec2(1./16.,1./16.);
        float letter=texture2D(atlas,uvA).a*on*ink;diffuseColor.rgb=mix(diffuseColor.rgb,vec3(.045,.05,.07),letter*.88);
        diffuseColor.rgb=mix(diffuseColor.rgb,vec3(dot(diffuseColor.rgb,vec3(.3,.5,.2)))*.6,vCell.w*.62);diffuseColor.rgb*=mix(1.,.2,vCell.z);}` : ""}`)
      .replace("#include <opaque_fragment>", `
        vec3 Nw=inverseTransformDirection(normal,viewMatrix),Vw=normalize(cameraPosition-vW);
        for(int i=0;i<${LAMPS};i++){vec3 o=lampP[i].xyz-vW;float d2=dot(o,o)*lampP[i].w;if(d2<40.){float wrap=smoothstep(-.55,.85,dot(Nw,normalize(o)));outgoingLight+=diffuseColor.rgb*lampC[i]*wrap/(1.+d2)*(1.-smoothstep(12.,40.,d2));}}
        float edge=pow(1.-clamp(dot(Nw,Vw),0.,1.),3.);outgoingLight+=rim*edge*(.16+.22*max(Nw.y,0.))*(.8+.4*fine);
        #include <opaque_fragment>`);
  };
  m.customProgramCacheKey = () => `paint${grain}${wood}${tile}${!!atlas}${face}`;
  return m;
}
export const skin = paint();
const V = (x = 0, y = 0, z = 0) => new T.Vector3(x, y, z);
const cache = new Map(), flat = (g) => (g.index ? g.toNonIndexed() : g);
const rbox = (w, h, d, r) => { const k = [w, h, d, r].map((x) => x.toFixed(3)).join(); if (!cache.has(k)) cache.set(k, r > 0.005 ? flat(new RoundedBoxGeometry(w, h, d, 2, min(r, w / 2.01, h / 2.01, d / 2.01))) : new T.BoxGeometry(w, h, d).toNonIndexed()); return cache.get(k); };
// Collects shapes into one vertex-coloured mesh, and their lit parts into another.
export class Kit {
  constructor() { this.a = { p: [], n: [], c: [] }; this.g = { p: [], n: [], c: [] }; }
  put(geo, color, x, y, z, o = {}, to = this.a) {
    const m = new T.Matrix4().compose(V(x, y, z), new T.Quaternion().setFromEuler(new T.Euler(o.rx || 0, o.ry || 0, o.rz || 0)), V(o.sx || 1, o.sy || 1, o.sz || 1)), nm = new T.Matrix3().getNormalMatrix(m), v = V(), c = new T.Color(color), P = geo.attributes.position, N = geo.attributes.normal;
    for (let i = 0; i < P.count; i++) { v.fromBufferAttribute(P, i).applyMatrix4(m); to.p.push(v.x, v.y, v.z); v.fromBufferAttribute(N, i).applyMatrix3(nm).normalize(); to.n.push(v.x, v.y, v.z); to.c.push(c.r, c.g, c.b); }
    return this;
  }
  box(w, h, d, c, x, y, z, o = {}) { return this.put(rbox(w, h, d, o.r ?? 0.07), c, x, y, z, o); }
  cyl(a, b, h, c, x, y, z, o = {}) { return this.put(new T.CylinderGeometry(a, b, h, o.seg || 24).toNonIndexed(), c, x, y, z, o); }
  ball(r, c, x, y, z, o = {}) { return this.put(flat(new T.SphereGeometry(r, 28, 16, 0, PI * 2, 0, o.half ? PI / 2 : PI)), c, x, y, z, o); }
  gable(w, d, h, c, x, y, z, o) { const s = new T.Shape([new T.Vector2(-d / 2, 0), new T.Vector2(d / 2, 0), new T.Vector2(0, h)]); const g = new T.ExtrudeGeometry(s, { depth: w, bevelEnabled: true, bevelSize: 0.04, bevelThickness: 0.04, bevelSegments: 1 }); g.translate(0, 0, -w / 2); g.rotateY(PI / 2); return this.put(g.index ? g.toNonIndexed() : g, c, x, y, z, o); }
  lit(w, h, d, c, x, y, z, o = {}) { return this.put(rbox(w, h, d, o.r ?? 0.03), c, x, y, z, o, this.g); }
  mesh(mat = skin) {
    const g = new T.Group(), geo = (s) => { const b = new T.BufferGeometry(); b.setAttribute("position", new T.Float32BufferAttribute(s.p, 3)); b.setAttribute("normal", new T.Float32BufferAttribute(s.n, 3)); b.setAttribute("color", new T.Float32BufferAttribute(s.c, 3)); return b; };
    if (this.a.p.length) { const m = new T.Mesh(geo(this.a), mat); m.castShadow = m.receiveShadow = true; g.add(m); }
    if (this.g.p.length) { g.glow = new T.MeshBasicMaterial({ vertexColors: true }); g.add(new T.Mesh(geo(this.g), g.glow)); }
    return g;
  }
}
// words painted on a surface. h is the letter height in world units
export const FONT = '"Fira Sans",system-ui,sans-serif';
export function words(text, h, color = "#f6ead2", o = {}) {
  const px = 96, c = document.createElement("canvas"), g = c.getContext("2d"), font = `${o.weight || 700} ${px}px ${FONT}`;
  g.font = font; const w = g.measureText(text).width; c.width = Math.ceil(w + 24); c.height = px * 1.36;
  g.font = font; g.textBaseline = "middle"; g.fillStyle = color; g.fillText(text, 12, c.height / 2 + 4);
  const t = new T.CanvasTexture(c); t.colorSpace = T.SRGBColorSpace; t.anisotropy = 8;
  const H = h * 1.36, W = min((H * c.width) / c.height, o.max || 1e9), m = new T.Mesh(new T.PlaneGeometry(W, (W * c.height) / c.width), new T.MeshBasicMaterial({ map: t, transparent: true, depthWrite: false, opacity: o.opacity ?? 1, toneMapped: false, polygonOffset: true, polygonOffsetFactor: -2 }));
  if (o.flat) m.rotation.x = -PI / 2; m.W = W; m.renderOrder = 3; return m;
}
// a name and its number on one dark plate, laid on the ground or hung on a wall
export function sign(name, n, h, { numC = "#fff", c = "#fbf0d8", bg = "rgba(14,24,31,.9)", flat: lie = false } = {}) {
  const px = 88, cv = document.createElement("canvas"), g = cv.getContext("2d"), big = `800 ${px * 1.22}px ${FONT}`, small = `600 ${px}px ${FONT}`;
  g.font = big; const a = n == null ? 0 : g.measureText(String(n)).width + 24; g.font = small; const b = g.measureText(name).width; cv.width = Math.ceil(a + b + 64); cv.height = Math.ceil(px * 1.5);
  g.fillStyle = bg; g.beginPath(); g.roundRect(0, 0, cv.width, cv.height, 26); g.fill(); g.textBaseline = "alphabetic"; const y = cv.height / 2 + px * 0.36;
  if (a) { g.font = big; g.fillStyle = numC; g.fillText(String(n), 32, y + px * 0.05); } g.font = small; g.fillStyle = c; g.fillText(name, 32 + a, y);
  const t = new T.CanvasTexture(cv); t.colorSpace = T.SRGBColorSpace; t.anisotropy = 8; const H = h * 1.5, W = (H * cv.width) / cv.height, m = new T.Mesh(new T.PlaneGeometry(W, H), new T.MeshBasicMaterial({ map: t, transparent: true, depthWrite: false, toneMapped: false, polygonOffset: true, polygonOffsetFactor: -3 }));
  if (lie) m.rotation.x = -PI / 2; m.W = W; m.renderOrder = 3; return m;
}
const haloTex = (() => { const c = document.createElement("canvas"); c.width = c.height = 128; const g = c.getContext("2d"), r = g.createRadialGradient(64, 64, 0, 64, 64, 64); r.addColorStop(0, "rgba(255,255,255,.9)"); r.addColorStop(0.2, "rgba(255,255,255,.32)"); r.addColorStop(0.5, "rgba(255,255,255,.08)"); r.addColorStop(1, "rgba(255,255,255,0)"); g.fillStyle = r; g.fillRect(0, 0, 128, 128); return new T.CanvasTexture(c); })();
export function halo(x, y, z, size, color, k = 0.5) { const s = new T.Sprite(new T.SpriteMaterial({ map: haloTex, color, transparent: true, opacity: k, depthWrite: false, blending: T.AdditiveBlending })); s.position.set(x, y, z); s.scale.setScalar(size); return s; }
// a way through points with every corner rounded to an arc of radius r, or less where the runs beside it are short; at(s) gives position and heading
export function way(points, r = 0.8) {
  const P = points.map((p) => V(...p)), out = [P[0].clone()];
  for (let i = 1; i < P.length - 1; i++) {
    const a = P[i - 1], b = P[i], c = P[i + 1], din = b.clone().sub(a).normalize(), dout = c.clone().sub(b).normalize(), turn = Math.acos(max(-1, min(1, din.dot(dout))));
    if (turn < 0.02 || turn > 3.1) { out.push(b.clone()); continue; }
    // a corner has the whole of an end run to itself, and half of one it shares with the next corner
    const room = min(a.distanceTo(b) / (i > 1 ? 2 : 1), b.distanceTo(c) / (i < P.length - 2 ? 2 : 1)), t = min(r * Math.tan(turn / 2), room), R = t / Math.tan(turn / 2);
    const s = b.clone().addScaledVector(din, -t), mid = dout.clone().sub(din).normalize().multiplyScalar(R / cos(turn / 2)).add(b), from = s.clone().sub(mid), n = ceil(turn / 0.1);
    for (let j = 0; j <= n; j++) { const q = (turn * j) / n; out.push(mid.clone().addScaledVector(from, cos(q)).addScaledVector(din, R * sin(q))); }
  }
  out.push(P.at(-1).clone()); const pts = out.filter((p, i) => !i || p.distanceTo(out[i - 1]) > 1e-4), L = [0]; for (let i = 1; i < pts.length; i++) L.push(L[i - 1] + pts[i].distanceTo(pts[i - 1]));
  const total = L.at(-1), at = (s) => { s = max(0, min(total, s)); let i = 1; while (i < L.length - 1 && L[i] < s) i++; const t = (s - L[i - 1]) / (L[i] - L[i - 1] || 1); return { p: pts[i - 1].clone().lerp(pts[i], t), d: pts[i].clone().sub(pts[i - 1]).normalize() }; };
  const near = (p) => { let b = 0, bd = 1e9; for (let s = 0; s <= total; s += 0.1) { const d = at(s).p.distanceTo(p); if (d < bd) { bd = d; b = s; } } return b; };
  return { pts, L, total, at, near };
}
// a line of dashes along the right-hand side of a way, printed by a shader. they run from start to end while `on` is up.
// `shift` slides the pattern, so lines that end together can share a road and still line up
const dashMat = (color, time, shift) => new T.ShaderMaterial({ transparent: true, depthWrite: false, side: T.DoubleSide, polygonOffset: true, polygonOffsetFactor: -1, uniforms: { time, color: { value: new T.Color(color) }, on: { value: 0 }, total: { value: 1 }, shift: { value: shift } },
  vertexShader: "varying vec2 u;void main(){u=uv;gl_Position=projectionMatrix*modelViewMatrix*vec4(position,1.);}",
  fragmentShader: `varying vec2 u;uniform float time,on,total,shift;uniform vec3 color;void main(){float ends=smoothstep(0.,.35,u.x)*smoothstep(0.,.35,total-u.x),s=fract((u.x+shift-time*1.3)/.62),aa=fwidth(u.x)/.62;
  float m=smoothstep(0.,.08+aa,s)*(1.-smoothstep(.5,.58+aa,s)),soft=1.-smoothstep(.6,1.,abs(u.y));gl_FragColor=vec4(color,m*soft*ends*mix(.34,1.,on));
  #include <colorspace_fragment>\n}` });
export function dashes(w, width, color, time, { side = 0, shift = 0 } = {}) {
  const pos = [], uv = [], idx = [], up = V(0, 1, 0);
  w.pts.forEach((p, i) => { const d = (w.pts[i + 1] || p).clone().sub(w.pts[i - 1] || p).normalize(), s = d.clone().cross(up).normalize(), a = side - width / 2, b = side + width / 2; pos.push(p.x + s.x * a, p.y, p.z + s.z * a, p.x + s.x * b, p.y, p.z + s.z * b); uv.push(w.L[i], -1, w.L[i], 1); if (i) { const k = i * 2; idx.push(k - 2, k - 1, k, k - 1, k + 1, k); } });
  const g = new T.BufferGeometry(); g.setAttribute("position", new T.Float32BufferAttribute(pos, 3)); g.setAttribute("uv", new T.Float32BufferAttribute(uv, 2)); g.setIndex(idx);
  const m = new T.Mesh(g, dashMat(color, time, shift)); m.material.uniforms.total.value = w.total; m.frustumCulled = false; m.renderOrder = 4; return m;
}
export function atlasOf(numbers) { const c = document.createElement("canvas"); c.width = c.height = 2048; const g = c.getContext("2d"); g.font = `700 52px ${FONT}`; g.textAlign = "center"; g.textBaseline = "middle"; g.fillStyle = "#000"; numbers.forEach((n, i) => g.fillText(n, (i % 16) * 128 + 64, (Math.floor(i / 16)) * 128 + 66)); const t = new T.CanvasTexture(c); t.flipY = false; t.anisotropy = 8; return t; }
// items as instanced crates. places: [{item, x,y,z,s, ry}]
export function crates(places, colorOf, { face = "y", stale = () => 0, size } = {}) {
  const numbers = places.map((p) => p.item.n), tex = atlasOf(numbers), geo = new RoundedBoxGeometry(1, 1, 1, 3, 0.13); size = size || [1, 1, 1];
  // the atlas reads top-down, so the cell's v runs backwards
  const cell = new Float32Array(places.length * 4); places.forEach((p, i) => cell.set([i % 16, Math.floor(i / 16), 0, stale(p.item)], i * 4));
  geo.setAttribute("cell", new T.InstancedBufferAttribute(cell, 4));
  const mat = paint({ rough: 0.55, grain: 1.1, atlas: tex, face, vertexColors: false });
  const m = new T.InstancedMesh(geo, mat, places.length), M = new T.Matrix4(), Q = new T.Quaternion(), E = new T.Euler();
  m.castShadow = m.receiveShadow = true; const lift = new Float32Array(places.length), want = new Float32Array(places.length), dim = new Float32Array(places.length);
  const hops = new Float32Array(places.length), gone = new Uint8Array(places.length);
  const set = (i) => { const p = places[i], s = gone[i] ? 0 : p.s ?? 1, up = abs(sin(hops[i] * PI * 2)) * hops[i] * 0.9; m.setMatrixAt(i, M.compose(V(p.x, p.y + up + (face === "y" ? lift[i] : 0), p.z + (face === "z" ? lift[i] : 0)), Q.setFromEuler(E.set(0, p.ry || 0, 0)), V(s * size[0], s * size[1], s * size[2]))); };
  places.forEach((p, i) => { set(i); m.setColorAt(i, new T.Color(colorOf(p.item))); });
  m.computeBoundingSphere(); m.frustumCulled = false;
  m.places = places;
  m.pickOut = (test, h = 0.5) => { places.forEach((p, i) => { const on = !test || test(p.item); want[i] = test && on ? h * (p.s ?? 1) : 0; dim[i] = on ? 0 : 1; }); m.moving = true; };
  // something happened to an item that stayed where it is
  m.hop = (n) => places.forEach((p, i) => { if (p.item.n === n) hops[i] = 1, m.moving = true; });
  m.hide = (test) => { places.forEach((p, i) => { const g = test(p.item.n) ? 1 : 0; if (g !== gone[i]) gone[i] = g, set(i); }); m.instanceMatrix.needsUpdate = true; };
  m.step = (dt) => { if (!m.moving) return; let go = false; for (let i = 0; i < places.length; i++) if (hops[i]) { hops[i] = max(0, hops[i] - dt / 1.1); set(i); go = true; } const k = 1 - exp(-dt * 9); for (let i = 0; i < places.length; i++) { const a = want[i] - lift[i], b = dim[i] - cell[i * 4 + 2]; if (abs(a) + abs(b) > 1e-3) { lift[i] += a * k; cell[i * 4 + 2] += b * k; set(i); go = true; } } m.instanceMatrix.needsUpdate = geo.attributes.cell.needsUpdate = true; m.moving = go; };
  return m;
}
// Camera: an orbit that eases, and frames any set of points inside the part of the canvas the header leaves free.
export class Rig {
  constructor(fov) { this.cam = new T.PerspectiveCamera(fov, 1, 0.5, 900); this.now = { x: 0, y: 0, z: 0, d: 40, az: 0, el: 0.8 }; this.want = { ...this.now }; this.inset = { t: 0, b: 0, l: 0, r: 0 }; this.limit = null; }
  place(s) { const c = this.cam; c.position.set(s.x + sin(s.az) * cos(s.el) * s.d, s.y + sin(s.el) * s.d, s.z + cos(s.az) * cos(s.el) * s.d); c.lookAt(s.x, s.y, s.z); c.updateMatrixWorld(); }
  frame(points, { az, el, pad = 1, min: dmin = 4 } = {}) {
    const s = { ...this.want, az: az ?? this.want.az, el: el ?? this.want.el }, c = V(); points.forEach((p) => c.add(p)); c.multiplyScalar(1 / points.length); Object.assign(s, { x: c.x, y: c.y, z: c.z });
    const { t, b, l, r } = this.inset, W = this.w, H = this.h, X0 = (l / W) * 2 - 1, X1 = 1 - (r / W) * 2, Y0 = (b / H) * 2 - 1, Y1 = 1 - (t / H) * 2, v = V(), tan = Math.tan((this.cam.fov * PI) / 360);
    for (let i = 0; i < 14; i++) { this.place(s); let a = 9, A = -9, e = 9, E = -9; for (const p of points) { v.copy(p).project(this.cam); a = min(a, v.x); A = max(A, v.x); e = min(e, v.y); E = max(E, v.y); } const k = max((A - a) / (X1 - X0), (E - e) / (Y1 - Y0)) * pad; const dx = ((a + A) / 2 - (X0 + X1) / 2) * tan * this.cam.aspect * s.d, dy = ((e + E) / 2 - (Y0 + Y1) / 2) * tan * s.d; const R = V().setFromMatrixColumn(this.cam.matrixWorld, 0), Up = V().setFromMatrixColumn(this.cam.matrixWorld, 1); s.x += R.x * dx + Up.x * dy; s.y += R.y * dx + Up.y * dy; s.z += R.z * dx + Up.z * dy; s.d = max(dmin, s.d * min(2, max(0.5, k))); }
    this.want = s; this.place(this.now); return s;
  }
  resize(w, h) { this.w = w; this.h = h; this.cam.aspect = w / h; this.cam.updateProjectionMatrix(); }
  step(dt, snap) { const k = snap ? 1 : 1 - exp(-dt * 5.2); let m = 0; for (const i in this.now) { const a = this.want[i] - this.now[i]; m += abs(a); this.now[i] += a * k; } this.place(this.now); return m > 1e-3; }
  pan(dx, dy) { const u = (2 * Math.tan((this.cam.fov * PI) / 360) * this.now.d) / this.h, R = V().setFromMatrixColumn(this.cam.matrixWorld, 0), Up = V().setFromMatrixColumn(this.cam.matrixWorld, 1); if (this.ground) { Up.y = 0; Up.normalize(); dy /= max(0.4, sin(this.now.el)); } for (const s of [this.want, this.now]) { s.x += (-R.x * dx + Up.x * dy) * u; s.y += (-R.y * dx + Up.y * dy) * u; s.z += (-R.z * dx + Up.z * dy) * u; if (this.limit) { const L = this.limit; s.x = max(L.min.x, min(L.max.x, s.x)); s.y = max(L.min.y, min(L.max.y, s.y)); s.z = max(L.min.z, min(L.max.z, s.z)); } } }
  zoom(f) { this.want.d = max(this.near || 6, min(this.far || 90, this.want.d * f)); }
}
// Crates on the move. Each ride is one thing that just happened to one item: it leaves where the item was, ends where the item is now, and is never repeated.
export class Rides {
  constructor(size) { this.size = size; this.live = []; this.group = new T.Group(); this.scene = null; }
  // the item's still crate stays out of sight while its ride is on
  has(n) { return this.live.some((c) => c.n === n); }
  add(c) {
    const g = new T.Group(), k = new Kit(); k.box(1, 1, 1, c.color, 0, 0, 0, { r: 0.12 }); g.add(k.mesh()); const t = words(String(c.n), 0.3, "#10131a", { weight: 800 }); t.rotation.x = -PI / 2; t.position.y = 0.515; g.add(t); g.visible = false;
    this.group.add(g); this.live.push({ ...c, g, t: 0, way: null });
  }
  // the floor was rebuilt: every ride finds its way again
  use(S) { this.scene = S; for (const c of this.live) c.way = null; this.hide(); }
  hide() { this.scene?.crates.forEach((m) => m.hide((n) => this.has(n))); }
  drop(c) { this.group.remove(c.g); c.g.traverse((o) => { if (!o.geometry) return; if (o.material.map) o.geometry.dispose(), o.material.map.dispose(), o.material.dispose(); else o.geometry.dispose(); }); }
  clear() { this.live.forEach((c) => this.drop(c)); this.live = []; this.hide(); }
  step(dt) {
    const busy = new Set(), landed = [];
    this.live = this.live.filter((c) => {
      if (busy.has(c.n)) return true; busy.add(c.n); // one ride at a time for one item
      const w = (c.way ??= this.scene.route(c)); c.t += dt; const u = min(1, c.t / w.time), d = w.total * w.ease(u), v = dt ? (d - (c.d ?? d)) / dt : 0; c.d = d;
      // it grows out of a door and shrinks into one; between a yard and a belt it is lifted across at the size it has there
      const size = this.size * min(w.door[0] ? min(1, 0.4 + d) : min(1, 0.75 + d * 0.25), w.door[1] ? min(1, 0.4 + w.total - d) : min(1, 0.75 + (w.total - d) * 0.25));
      c.g.visible = true; c.g.position.copy(w.at(d, size)); c.g.scale.setScalar(size); w.on(d).forEach((name) => this.scene.belts.carry(name, v));
      if (u < 1) return true; this.drop(c); landed.push(c); return false;
    });
    if (landed.length) { this.hide(); landed.forEach((c) => { this.scene.poke(c.to); this.scene.crates.forEach((m) => m.hop(c.n)); }); }
  }
}
export class Spring { constructor() { this.x = 0; this.v = 0; } hit(f = 1) { this.v += f * 3.4; } get calm() { return abs(this.x) + abs(this.v) < 1e-3; } step(dt) { if (this.calm) return (this.x = this.v = 0); const n = Math.ceil(dt / 0.008); for (let i = 0; i < n; i++) { const h = dt / n; this.v += (-210 * this.x - 11 * this.v) * h; this.x += this.v * h; } return this.x; } }
// night air at the far plane: the peach's clouds, in this floor's colours
export function sky(top, low, glowC, strength = 1) {
  const m = new T.Mesh(new T.PlaneGeometry(2, 2), new T.ShaderMaterial({ depthWrite: false, depthTest: true, uniforms: { field: U.field, time: { value: 0 }, a: { value: new T.Color(top) }, b: { value: new T.Color(low) }, c: { value: new T.Color(glowC) }, k: { value: strength }, asp: { value: 1 } }, vertexShader: "varying vec2 v;void main(){v=uv;gl_Position=vec4(position.xy,1.,1.);}",
    fragmentShader: `varying vec2 v;uniform highp sampler3D field;uniform float time,k,asp;uniform vec3 a,b,c;float n3(vec2 p){return texture(field,vec3(p,3.7)/64.).r-.5;}
    float cloud(vec2 p){float n=0.,s=.57;for(int i=0;i<5;i++){n+=s*n3(p);p=mat2(1.69,-1.24,1.24,1.69)*p+3.51;s*=.53;}return n;}
    void main(){vec2 p=(v-.5)*vec2(asp,1.);float f=cloud(p*3.+vec2(time*.012,.4)),g=cloud(p*6.+f);vec3 col=mix(b,a,smoothstep(-.1,1.,v.y+.25*f));col+=c*k*max(0.,f*.5+.16+g*.3)*smoothstep(.1,.9,v.y);col+=n3(gl_FragCoord.xy)*.008;gl_FragColor=vec4(col,1.);
    #include <colorspace_fragment>\n}` }));
  m.frustumCulled = false; m.renderOrder = -5; return m;
}
// soft contact shadows under everything that stands on a plane, drawn once
export function contact(rects, w, d, cx, cz, y = 0.012, k = 0.55) {
  const S = 1024 / max(w, d), c = document.createElement("canvas"); c.width = w * S; c.height = d * S; const g = c.getContext("2d"); g.shadowColor = `rgba(0,0,0,${k})`; g.shadowBlur = S * 1.1; g.shadowOffsetX = 5000; g.fillStyle = "#000";
  for (const [x, z, a, b] of rects) g.fillRect((x - a / 2 - cx + w / 2) * S - 5000, (z - b / 2 - cz + d / 2) * S, a * S, b * S);
  const m = new T.Mesh(new T.PlaneGeometry(w, d), new T.MeshBasicMaterial({ map: new T.CanvasTexture(c), transparent: true, depthWrite: false, toneMapped: false })); m.rotation.x = -PI / 2; m.position.set(cx, y, cz); m.renderOrder = 0; return m;
}
export const box3 = (x, y, z, w, h, d) => new T.Box3(V(x - w / 2, y, z - d / 2), V(x + w / 2, y + h, z + d / 2));
export const cornersOf = (b) => [0, 1, 2, 3, 4, 5, 6, 7].map((i) => V(i & 1 ? b.max.x : b.min.x, i & 2 ? b.max.y : b.min.y, i & 4 ? b.max.z : b.min.z));
export { V };
