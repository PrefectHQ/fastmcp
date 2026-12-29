// One builder per kind of station, so each building looks like the job it does and
// moves when that job is happening. A builder returns the group, the window
// material that glows while it works, an animate(now, dt, busy) hook, and the
// parts that animate moves (everything else stays put, so the floor merges it).

import * as THREE from "three";

const mat = (c, extra = {}) => new THREE.MeshLambertMaterial({ color: c, flatShading: true, ...extra });
const box = (w, h, d, m) => { const o = new THREE.Mesh(new THREE.BoxGeometry(w, h, d), m); o.castShadow = o.receiveShadow = true; return o; };
const cyl = (rt, rb, h, m, seg = 10) => { const o = new THREE.Mesh(new THREE.CylinderGeometry(rt, rb, h, seg), m); o.castShadow = o.receiveShadow = true; return o; };
const at = (o, x, y, z) => { o.position.set(x, y, z); return o; };
const ease = (v, target, dt, k = 6) => v + (target - v) * (1 - Math.exp(-dt * k));

const C = {
  cream: "#efe3cf", teal: "#2f6f6a", mustard: "#e8b931", terra: "#d9704a", wood: "#8a5a3b", navy: "#2b3f63",
  steel: "#8b939b", dark: "#2a2a2a", purple: "#7a5aa6", red: "#c9483a", green: "#62c46f", glass: "#9fd3e0",
};

function windowMat() {
  return new THREE.MeshLambertMaterial({ color: "#2a3a40", emissive: new THREE.Color("#ffa94d"), emissiveIntensity: 0 });
}
// a row of lit windows along the camera-facing (+z) and +x faces
function windows(g, w, d, y, win, every = 1.4) {
  const n = Math.max(1, Math.floor(w / every));
  for (let i = 0; i < n; i++) g.add(at(new THREE.Mesh(new THREE.BoxGeometry(0.6, 0.7, 0.05), win), -w / 2 + (w / n) * (i + 0.5), y, d / 2 + 0.03));
  const m = Math.max(1, Math.floor(d / every));
  for (let i = 0; i < m; i++) g.add(at(new THREE.Mesh(new THREE.BoxGeometry(0.05, 0.7, 0.6), win), w / 2 + 0.03, y, -d / 2 + (d / m) * (i + 0.5)));
}
function gable(w, d, h, m) {
  // a pitched roof: a triangular prism along x
  const s = new THREE.Shape(); s.moveTo(-d / 2, 0); s.lineTo(d / 2, 0); s.lineTo(0, h); s.lineTo(-d / 2, 0);
  const geo = new THREE.ExtrudeGeometry(s, { depth: w, bevelEnabled: false });
  geo.translate(0, 0, -w / 2); geo.rotateY(Math.PI / 2);
  const o = new THREE.Mesh(geo, m); o.castShadow = o.receiveShadow = true; return o;
}

const builders = {
  // a warehouse with roll-up loading doors that open as things arrive, and a truck
  dock(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, o.h, o.d, mat(C.navy)), 0, o.h / 2, 0));
    g.add(at(gable(o.w + 0.3, o.d + 0.3, 1.2, mat("#3d5a8a")), 0, o.h, 0));
    // the three roll-up doors move as one
    const doors = at(new THREE.Group(), o.w / 2 + 0.06, 0.95, 0);
    for (let i = -1; i <= 1; i++) {
      g.add(at(box(0.08, 1.9, 1.5, mat("#1a2238")), o.w / 2 + 0.02, 0.95, i * 2));
      doors.add(at(box(0.1, 1.9, 1.4, mat("#c9cfd6")), 0, 0, i * 2));
    }
    g.add(doors);
    g.add(at(box(1.2, 0.35, o.d, mat("#6b6f75")), o.w / 2 + 0.6, 0.17, 0)); // loading ramp
    const truck = new THREE.Group();
    truck.add(at(box(2.2, 1.3, 1.1, mat(C.cream)), 0, 0.85, 0));
    truck.add(at(box(0.8, 0.9, 1.1, mat(C.terra)), -1.5, 0.65, 0));
    for (const x of [-1.4, 0.6]) for (const z of [-0.55, 0.55]) truck.add(at(cyl(0.25, 0.25, 0.15, mat(C.dark), 8), x, 0.25, z).rotateX(Math.PI / 2));
    truck.position.set(-o.w / 2 - 2, 0, 2.2); truck.rotation.y = Math.PI;
    g.add(truck);
    windows(g, o.w, o.d, o.h * 0.75, win, 1.6);
    let open = 0;
    return { group: g, glow: win, moving: [doors, truck], animate(now, dt, busy) {
      open = ease(open, busy ? 1 : 0, dt, 3);
      doors.scale.y = 1 - open * 0.85; doors.position.y = 0.95 + open * 0.8;
      truck.position.x = -o.w / 2 - 2 - (busy ? Math.sin(now / 900) * 0.15 : 0);
    } };
  },

  // a toll booth with a striped barrier arm and a traffic light
  gate(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(1.6, 2.2, 1.6, mat(C.mustard)), 0, 1.1, -2.2));
    g.add(at(box(1.9, 0.25, 1.9, mat(C.dark)), 0, 2.32, -2.2));
    g.add(at(new THREE.Mesh(new THREE.BoxGeometry(1.2, 0.7, 0.05), win), 0, 1.5, -1.38));
    const arm = new THREE.Group();
    for (let i = 0; i < 6; i++) arm.add(at(box(0.18, 0.18, 0.7, mat(i % 2 ? C.red : "#f4f1ea")), 0, 0, 0.35 + i * 0.7));
    arm.position.set(0.6, 1.1, -1.4); g.add(arm);
    g.add(at(cyl(0.12, 0.12, 2.6, mat(C.dark), 6), -0.9, 1.3, 1.6));
    const red = mat("#3a1612", { emissive: new THREE.Color("#ff3b2e"), emissiveIntensity: 0.2 });
    const green = mat("#123a1a", { emissive: new THREE.Color("#3bff6a"), emissiveIntensity: 0.9 });
    g.add(at(box(0.5, 1.0, 0.4, mat(C.dark)), -0.9, 2.9, 1.6));
    g.add(at(cyl(0.16, 0.16, 0.06, red, 10), -0.9, 3.15, 1.82).rotateX(Math.PI / 2));
    g.add(at(cyl(0.16, 0.16, 0.06, green, 10), -0.9, 2.7, 1.82).rotateX(Math.PI / 2));
    let lift = 0;
    return { group: g, glow: win, moving: [arm], animate(now, dt, busy, hot) {
      // the arm lifts to let work through; held work turns the light red
      lift = ease(lift, busy && !hot ? 1 : 0, dt, 4);
      arm.rotation.x = -lift * 1.3;
      red.emissiveIntensity = hot ? 0.6 + 0.4 * Math.sin(now / 200) : 0.15;
      green.emissiveIntensity = hot ? 0.1 : 0.9;
    } };
  },

  // Prefect: tanks and pipes, a hopper on top that turns while flows run
  intake(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, 1.8, o.d, mat(C.cream)), 0, 0.9, 0));
    g.add(at(box(o.w + 0.2, 0.2, o.d + 0.2, mat(C.teal)), 0, 1.9, 0));
    const tanks = [-1.2, 1.2].map((x) => { const t = at(cyl(0.85, 0.85, 2.6, mat("#3f7fc0"), 12), x, 3.3, -0.6); g.add(t); g.add(at(new THREE.Mesh(new THREE.SphereGeometry(0.85, 12, 6, 0, Math.PI * 2, 0, Math.PI / 2), mat("#3f7fc0")), x, 4.6, -0.6)); return t; });
    g.add(at(cyl(0.18, 0.18, 2.4, mat(C.steel), 8), 0, 3.9, -0.6).rotateZ(Math.PI / 2));
    const hopper = at(cyl(0.9, 0.3, 1.0, mat(C.mustard), 8), 0, 2.6, 1.2); g.add(hopper);
    windows(g, o.w, o.d, 1.0, win);
    return { group: g, glow: win, moving: [hopper, ...tanks], animate(now, dt, busy) {
      if (busy) hopper.rotation.y += dt * 2.5;
      tanks.forEach((t, i) => (t.scale.y = 1 + (busy ? Math.sin(now / 300 + i) * 0.02 : 0)));
    } };
  },

  // an agent step: an observatory whose dome turns while it works on an item.
  // The dome takes its colour from the model, so steps on one model match.
  agent(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, 2.4, o.d, mat(C.cream)), 0, 1.2, 0));
    g.add(at(box(o.w + 0.2, 0.2, o.d + 0.2, mat(C.purple)), 0, 2.5, 0));
    const dome = new THREE.Group();
    dome.add(new THREE.Mesh(new THREE.SphereGeometry(1.9, 14, 8, 0, Math.PI * 2, 0, Math.PI / 2), mat(o.tint || "#b9b3c9")));
    dome.add(at(box(0.6, 1.95, 0.25, mat("#1a1625")), 0, 0.98, 1.6).rotateX(-0.45));
    const scope = at(cyl(0.22, 0.3, 2.2, mat(C.dark), 8), 0, 1.6, 1.2); scope.rotation.x = 0.9; dome.add(scope);
    dome.position.y = 2.6; g.add(dome);
    windows(g, o.w, o.d, 1.3, win);
    return { group: g, glow: win, moving: [dome, scope], animate(now, dt, busy) {
      if (busy) dome.rotation.y += dt * 0.9;
      scope.rotation.x = 0.9 + (busy ? Math.sin(now / 1700) * 0.15 : 0);
    } };
  },

  // a code step: a flat-roofed machine shop with a ram that taps and a stack light
  code(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, o.h, o.d, mat(C.cream)), 0, o.h / 2, 0));
    g.add(at(box(o.w + 0.3, 0.25, o.d + 0.3, mat(C.teal)), 0, o.h + 0.12, 0));
    g.add(at(cyl(0.1, 0.1, 1.2, mat(C.dark), 6), 1.6, o.h + 0.8, 1.6));
    const lamps = [["#ff4a3a", 0], ["#ffc23a", 1], ["#3bff6a", 2]].map(([c, i]) => {
      const m = mat(c, { emissive: new THREE.Color(c), emissiveIntensity: 0.1 });
      g.add(at(cyl(0.32, 0.32, 0.38, m, 10), 1.6, o.h + 1.5 + i * 0.4, 1.6)); return m;
    });
    const ram = at(box(0.6, 1.0, 0.6, mat(C.steel)), -1.0, o.h + 1.2, -0.5); g.add(ram);
    g.add(at(box(1.6, 0.15, 1.6, mat(C.dark)), -1.0, o.h + 0.3, -0.5));
    g.add(at(box(0.15, 2.2, 0.15, mat(C.dark)), -1.7, o.h + 1.1, -0.5));
    g.add(at(box(1.6, 0.15, 0.3, mat(C.dark)), -1.0, o.h + 2.2, -0.5));
    windows(g, o.w, o.d, o.h * 0.55, win);
    return { group: g, glow: win, moving: [ram], animate(now, dt, busy) {
      ram.position.y = o.h + 1.2 - (busy ? Math.max(0, Math.sin(now / 160)) * 0.55 : 0);
      const phase = Math.floor(now / 700) % 3;
      lamps.forEach((m, i) => (m.emissiveIntensity = busy ? (i === phase ? 1.2 : 0.1) : i === 2 ? 0.7 : 0.1));
    } };
  },

  // a routine beside the plan: a hut with a clock whose hand sweeps while it runs
  routine(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, o.h, o.d, mat(C.cream)), 0, o.h / 2, 0));
    g.add(at(gable(o.w + 0.3, o.d + 0.3, 0.9, mat("#4b5a63")), 0, o.h, 0));
    g.add(at(cyl(0.62, 0.62, 0.12, mat("#f4f1ea"), 14), 0, o.h - 0.1, o.d / 2 + 0.1).rotateX(Math.PI / 2));
    const hand = at(new THREE.Group(), 0, o.h - 0.1, o.d / 2 + 0.2);
    hand.add(at(box(0.09, 0.5, 0.05, mat(C.dark)), 0, 0.22, 0)); g.add(hand);
    windows(g, o.w, o.d, 0.7, win);
    return { group: g, glow: win, moving: [hand], animate(now, dt, busy) { if (busy) hand.rotation.z -= dt * 3; } };
  },

  // the maintainer's house: pitched roof, porch light, a chimney when they're in
  desk(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, 3.0, o.d, mat(C.terra)), 0, 1.5, 0));
    g.add(at(gable(o.w + 0.6, o.d + 0.6, 2.0, mat(C.wood)), 0, 3.0, 0));
    g.add(at(box(0.9, 1.6, 0.08, mat("#5a3420")), 0, 0.8, o.d / 2 + 0.04));
    g.add(at(box(1.6, 0.12, 1.2, mat(C.wood)), 0, 1.75, o.d / 2 + 0.6));
    for (const x of [-0.7, 0.7]) g.add(at(box(0.1, 1.7, 0.1, mat(C.wood)), x, 0.85, o.d / 2 + 1.1));
    const porch = new THREE.PointLight("#ffcf7a", 0, 6); porch.position.set(0, 1.6, o.d / 2 + 0.6); g.add(porch);
    g.add(at(box(0.6, 1.4, 0.6, mat("#6b4a3a")), o.w / 2 - 1, 4.4, -0.8));
    // the maintainer, at the desk by the window
    const me = new THREE.Group();
    me.add(at(cyl(0.22, 0.28, 0.7, mat("#2b3f63"), 8), 0, 0.35, 0));
    me.add(at(new THREE.Mesh(new THREE.SphereGeometry(0.2, 8, 6), mat("#e2b48c")), 0, 0.9, 0));
    me.position.set(1.4, 0, o.d / 2 + 0.9); g.add(me);
    windows(g, o.w, o.d, 2.0, win, 1.6);
    return { group: g, glow: win, chimney: [o.w / 2 - 1, 5.2, -0.8], moving: [me], animate(now, dt, busy) {
      porch.intensity = ease(porch.intensity, busy ? 6 : 1.2, dt, 2);
      me.position.y = busy ? Math.abs(Math.sin(now / 250)) * 0.12 : 0;
      me.rotation.y = busy ? Math.sin(now / 2000) * 0.6 : 0;
    } };
  },

  // the fastmcp works: sawtooth roof, twin stacks, a big gear on the side
  press(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, 3.6, o.d, mat(C.teal)), 0, 1.8, 0));
    for (let i = 0; i < 3; i++) {
      const t = gable(o.w + 0.2, 2.0, 1.1, mat(C.mustard));
      t.position.set(0, 3.6, -o.d / 2 + 1 + i * 2); t.scale.set(1, 1, 1); g.add(t);
    }
    // the stacks are the tallest, plainest verticals on the floor, with one brass band
    for (const z of [-1.8, -0.2]) { g.add(at(cyl(0.42, 0.42, 7.2, mat("#6b665e"), 6), -o.w / 2 + 0.9, 7.2, z)); g.add(at(cyl(0.44, 0.44, 0.35, mat("#c9a24a"), 6), -o.w / 2 + 0.9, 9.6, z)); }
    const gear = new THREE.Group();
    gear.add(cyl(1.2, 1.2, 0.3, mat(C.mustard), 16).rotateX(Math.PI / 2));
    for (let i = 0; i < 10; i++) { const t = box(0.35, 0.45, 0.3, mat(C.mustard)); const p = new THREE.Group(); p.rotation.z = (i / 10) * Math.PI * 2; t.position.y = 1.35; p.add(t); gear.add(p); }
    gear.add(cyl(0.3, 0.3, 0.4, mat(C.dark), 8).rotateX(Math.PI / 2));
    gear.position.set(0.6, 2.2, o.d / 2 + 0.25); g.add(gear);
    windows(g, o.w, o.d, 1.2, win);
    return { group: g, glow: win, chimney: [-o.w / 2 + 0.9, 10.9, -1.8], moving: [gear], animate(now, dt, busy) {
      if (busy) gear.rotation.z -= dt * 2.2;
    } };
  },

  // a launch pad with a service tower
  pad(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, o.h, o.d, mat("#3b4048")), 0, o.h / 2, 0));
    const ring = new THREE.Mesh(new THREE.TorusGeometry(1.1, 0.12, 6, 24), mat(C.mustard)); ring.rotation.x = -Math.PI / 2; ring.position.y = o.h + 0.05; g.add(ring);
    const tower = mat(C.red);
    for (const [x, z] of [[1.6, -1.6], [1.6, -0.9], [2.3, -1.6], [2.3, -0.9]]) g.add(at(box(0.12, 4.2, 0.12, tower), x, 2.1, z));
    for (let y = 0.6; y < 4.2; y += 0.8) g.add(at(box(0.85, 0.08, 0.85, tower), 1.95, y, -1.25));
    const beacon = mat("#ff3b2e", { emissive: new THREE.Color("#ff3b2e"), emissiveIntensity: 0.2 });
    g.add(at(new THREE.Mesh(new THREE.SphereGeometry(0.15, 8, 6), beacon), 1.95, 4.35, -1.25));
    return { group: g, glow: win, moving: [], animate(now, dt, busy) {
      beacon.emissiveIntensity = busy ? (Math.floor(now / 600) % 2 ? 1.5 : 0.15) : 0.15;
    } };
  },

  // a crusher: hopper on top, two drums that grind closed work
  recycle(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, 2.2, o.d, mat("#8a3b34")), 0, 1.1, 0));
    g.add(at(cyl(2.0, 1.0, 1.4, mat("#5a2d2d"), 4), 0, 2.9, 0).rotateY(Math.PI / 4));
    const drums = [-0.55, 0.55].map((x) => { const d = cyl(0.5, 0.5, 2.2, mat(C.steel), 8); d.rotation.z = Math.PI / 2; d.position.set(0, 2.35, x); g.add(d); return d; });
    g.add(at(box(1.8, 1.0, 1.2, mat("#3f6b4e")), o.w / 2 + 1.2, 0.5, 1.2)); // dumpster
    windows(g, o.w, o.d, 1.1, win);
    return { group: g, glow: win, moving: drums, animate(now, dt, busy) {
      if (busy) drums.forEach((d, i) => (d.rotation.x += dt * 4 * (i ? -1 : 1)));
    } };
  },

  // a label printer: a spool feeds a ribbon of tags
  labeler(o) {
    const g = new THREE.Group(), win = windowMat();
    g.add(at(box(o.w, o.h, o.d, mat(C.cream)), 0, o.h / 2, 0));
    g.add(at(box(o.w + 0.2, 0.2, o.d + 0.2, mat(C.terra)), 0, o.h + 0.1, 0));
    const spool = cyl(0.9, 0.9, 1.4, mat("#f4f1ea"), 14); spool.rotation.x = Math.PI / 2; spool.position.set(0, o.h + 1.1, 0); g.add(spool);
    g.add(at(cyl(0.3, 0.3, 1.5, mat(C.terra), 8), 0, o.h + 1.1, 0).rotateX(Math.PI / 2));
    const tags = [];
    for (let i = 0; i < 5; i++) { const t = at(box(0.5, 0.04, 0.35, mat(["#e8743f", "#3fb8a8", "#b49be8", "#d8c08a", "#e8743f"][i])), 0, o.h + 0.25, 0); t.userData.p = i / 5; g.add(t); tags.push(t); }
    windows(g, o.w, o.d, o.h * 0.55, win);
    return { group: g, glow: win, moving: [spool, ...tags], animate(now, dt, busy) {
      if (busy) spool.rotation.y += dt * 3;
      for (const t of tags) { t.userData.p = (t.userData.p + dt * (busy ? 0.5 : 0)) % 1; t.position.x = 0.9 + t.userData.p * 2.2; t.visible = busy; }
    } };
  },
};

export function buildStation(key, o) {
  const b = (builders[o.shape || key] || builders.intake)(o);
  b.group.position.set(o.x, 0, o.z);
  b.group.traverse((m) => { if (m.isMesh) { m.castShadow = true; m.receiveShadow = true; m.userData.station = key; } });
  return b;
}
