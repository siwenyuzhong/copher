import * as THREE from "three";

// 3D 生产流水线（固定浅机位、明亮软阴影低模风格）：远侧两面墙 + 窗户围出厂房房间感。
// S 型传送带固定三排、无桥梁。三个固定岗位永不走动：起点审核员、中段检测员（配一台检测机）、
// 尾部验收员。背墙一张"生产排单"桌，一台搬运机器人沿左侧纵巷往返取盒送到传送带起点。
// 盒子流程：排单桌 → 机器人搬运 → 起点审核 → S 型带运输 → 中段检测 → 尾部验收 → 验收区码垛。
// 传送带右侧是指挥中心：大屏实时显示生产数据，屏前坐着三名指挥员。
// 配色取自应用主题令牌 + 饱和领圈色。

export type FactoryStatus = "done" | "running" | "blocked" | "waiting" | "pending";
export interface FactoryTask {
  id: string;
  subject: string;
  position: number;
  status: FactoryStatus;
}
export type Quality = "low" | "med" | "high";
export interface FactoryParams {
  beltSpeed: number;
  packSpeed: number;
  light: number;
  quality: Quality;
}
export interface FactoryPalette {
  bright: boolean;
  bg: string;
  floor: string;
  accent: string;
  ok: string;
  warn: string;
  faint: string;
  fg: string;
  surface: string;
  line: string;
}

export const DEFAULT_PARAMS: FactoryParams = {
  beltSpeed: 1,
  packSpeed: 1,
  light: 1,
  quality: "high",
};

const SPACING = 2.6;
const ROW_GAP = 3.8;
const BELT_Y = 0.62;
const SHELF_COLS = 4;
const TABLE_X = -3.6;
const DECK_BACK_Z = -4.3;
// 机器人纵巷：在排单桌右缘与传送带引入段之间，往返都不穿任何物体。
const ROBOT_LANE_X = -1.7;
const REVIEW_PT = { x: -0.9, z: 0 };
const INSPECT_PT = { x: 1.3, z: ROW_GAP };
const ACCEPT_PT = { x: 3.25, z: ROW_GAP * 2 };
const PILE_X = 4.6;
const PILE_Z = ROW_GAP * 2;
const CMD_X = 6.4;
const CMD_Z = 2.0;
const CMD_ROT = 0.5;
const CMD_SEAT_LZ = 1.9;
const CMD_SEAT_LXS = [-1.2, 0, 1.2];
const WALL_H = 3.6;
const WALL_T = 0.24;
const WALL_LEFT_X = -5.5;
const BACK_WALL_Z = -4.6;
const ROOM_RIGHT_X = 8.7;
const REVIEW_DUR = 1.2;
const INSPECT_DUR = 1.5;
const ACCEPT_DUR = 1.0;

type BoxState = "shelf" | "carried" | "review" | "belt" | "inspect" | "accept" | "lift" | "drop" | "pile";
type RobotMode = "home" | "toTable" | "grab" | "toStart" | "place" | "return";
type Role = "review" | "inspect" | "accept";

interface Job {
  id: string;
  index: number;
  status: FactoryStatus;
  subject: string;
  box: THREE.Group;
  boxState: BoxState;
  t: number;
  s: number;
  pileSlot: number;
  liftFrom: THREE.Vector3;
  dropFrom: THREE.Vector3;
  queued: boolean;
}

interface Actor {
  group: THREE.Group;
  body: THREE.Mesh;
  head: THREE.Group;
  armL: THREE.Mesh;
  armR: THREE.Mesh;
  collarMat: THREE.MeshStandardMaterial;
  zz: THREE.Sprite | null;
  label: THREE.Sprite | null;
  labelTex: THREE.CanvasTexture | null;
  phase: number;
}

interface JobSnapshot {
  state: BoxState;
  t: number;
  s: number;
  pileSlot: number;
  queued: boolean;
}
interface RobotSnapshot {
  mode: RobotMode;
  carryId: string | null;
  t: number;
  pathIdx: number;
  path: [number, number, number][];
  x: number;
  z: number;
  rot: number;
}
interface ScopeSnapshot {
  jobs: Map<string, JobSnapshot>;
  robot: RobotSnapshot;
  pileCount: number;
}

// 切会话（openSession 会先把 tasks 清空）和收起这一列都会让 3D 场景重挂载。这里按会话
// 记住最后一次看到的状态，回到那条会话时照原样摆回去 —— 否则新场景把每个任务当成
// "第一次见到"，机器人又会去排单桌取一轮货、从头播一遍。只留最近若干条，避免长会话
// 列表一直涨。
const SNAPSHOTS = new Map<string, ScopeSnapshot>();
const SNAPSHOT_LIMIT = 12;

function radialShadowTexture(): THREE.CanvasTexture {
  const c = document.createElement("canvas");
  c.width = c.height = 128;
  const g = c.getContext("2d")!;
  const grad = g.createRadialGradient(64, 64, 8, 64, 64, 62);
  grad.addColorStop(0, "rgba(0,0,0,0.42)");
  grad.addColorStop(0.6, "rgba(0,0,0,0.16)");
  grad.addColorStop(1, "rgba(0,0,0,0)");
  g.fillStyle = grad;
  g.fillRect(0, 0, 128, 128);
  return new THREE.CanvasTexture(c);
}

function roundRect(g: CanvasRenderingContext2D, x: number, y: number, w: number, h: number, r: number) {
  g.beginPath();
  g.moveTo(x + r, y);
  g.arcTo(x + w, y, x + w, y + h, r);
  g.arcTo(x + w, y + h, x, y + h, r);
  g.arcTo(x, y + h, x, y, r);
  g.arcTo(x, y, x + w, y, r);
  g.closePath();
}

export class FactoryScene {
  private container: HTMLElement;
  private renderer: THREE.WebGLRenderer;
  private scene = new THREE.Scene();
  private camera: THREE.PerspectiveCamera;
  private clock = new THREE.Clock();
  private raf = 0;
  private ro: ResizeObserver;
  private params: FactoryParams = { ...DEFAULT_PARAMS };
  private palette: FactoryPalette;
  private jobs = new Map<string, Job>();
  private lineGroup = new THREE.Group();
  private tableGroup = new THREE.Group();
  private actorGroup = new THREE.Group();
  private boxGroup = new THREE.Group();
  private beltTexH!: THREE.CanvasTexture;
  private beltTexV!: THREE.CanvasTexture;
  private beltTexs: { tex: THREE.Texture; horiz: boolean; sign: number }[] = [];
  private tableTex!: THREE.CanvasTexture;
  private tableRows = 1;
  private acceptSign!: THREE.Sprite;
  private acceptSignTex!: THREE.CanvasTexture;
  private pathPts: THREE.Vector3[] = [];
  private pathCum: number[] = [];
  private pathTotal = 0;
  private sReview = 0;
  private sInspect = 0;
  private sAccept = 0;
  private pileCount = 0;
  private active = false;
  private shadowTex = radialShadowTexture();
  private geom = new Map<string, THREE.BufferGeometry>();
  private mats = new Set<THREE.Material>();
  private keyLight: THREE.DirectionalLight;
  private rimLight: THREE.DirectionalLight;
  private fillLight: THREE.DirectionalLight;
  private hemi: THREE.HemisphereLight;
  private floorMesh: THREE.Mesh | null = null;
  private disposed = false;
  private lastN = -1;
  // 这张快照属于哪条会话；空串表示草稿或还没拿到会话，不参与保存。
  private scope = "";

  private stations: Record<Role, Actor> = {} as Record<Role, Actor>;
  private piston!: THREE.Mesh;
  private scanHead!: THREE.Mesh;
  private scanMat!: THREE.MeshStandardMaterial;
  private machineScreenMat!: THREE.MeshStandardMaterial;
  private machineScreenTex!: THREE.CanvasTexture;
  private robot!: {
    group: THREE.Group;
    eyeMat: THREE.MeshStandardMaterial;
    tipMat: THREE.MeshStandardMaterial;
    mode: RobotMode;
    path: THREE.Vector3[];
    pathIdx: number;
    t: number;
    carryId: string | null;
  };
  private commanders: Actor[] = [];
  private cmdTex!: THREE.CanvasTexture;
  private cmdTimer = 0;
  private cmdDirty = true;

  constructor(container: HTMLElement, palette: FactoryPalette) {
    this.container = container;
    this.palette = palette;
    const w = Math.max(1, container.clientWidth);
    const h = Math.max(1, container.clientHeight);
    this.renderer = new THREE.WebGLRenderer({ antialias: true, alpha: false, powerPreference: "high-performance" });
    this.renderer.setSize(w, h, false);
    // 绝对定位：画布像素高度不参与父级 flex 的固有高度计算，列高变化时才能跟着缩。
    this.renderer.domElement.style.position = "absolute";
    this.renderer.domElement.style.inset = "0";
    this.renderer.domElement.style.width = "100%";
    this.renderer.domElement.style.height = "100%";
    this.renderer.domElement.style.display = "block";
    container.appendChild(this.renderer.domElement);

    this.camera = new THREE.PerspectiveCamera(42, w / h, 0.1, 200);
    this.camera.position.set(6, 6, 12);

    this.hemi = new THREE.HemisphereLight(0xffffff, 0x8899aa, 1);
    this.keyLight = new THREE.DirectionalLight(0xfff2e0, 1.4);
    this.keyLight.position.set(6, 10, 6);
    this.rimLight = new THREE.DirectionalLight(0x5b8cff, 1.0);
    this.rimLight.position.set(-8, 5, -6);
    this.fillLight = new THREE.DirectionalLight(0xbfd8ff, 0.5);
    this.fillLight.position.set(0, 3, 10);
    this.scene.add(this.hemi, this.keyLight, this.rimLight, this.fillLight);
    this.scene.add(this.lineGroup, this.tableGroup, this.actorGroup, this.boxGroup);

    this.applyPalette(palette);
    this.applyQuality();
    this.buildBelt();
    this.buildWalls();
    this.buildPile();
    this.buildStations();
    this.buildRobot();
    this.buildCommand();
    this.buildTable(0);
    this.fitCamera();
    this.ro = new ResizeObserver(() => this.resize());
    this.ro.observe(container);
    requestAnimationFrame(() => {
      if (!this.disposed) this.resize();
    });
    this.loop();
  }

  // ---- caches ----
  private box(w: number, h: number, d: number): THREE.BufferGeometry {
    const k = `b${w},${h},${d}`;
    let g = this.geom.get(k);
    if (!g) { g = new THREE.BoxGeometry(w, h, d); this.geom.set(k, g); }
    return g;
  }
  private sphere(r: number, ws = 18, hs = 14): THREE.BufferGeometry {
    const k = `s${r},${ws},${hs}`;
    let g = this.geom.get(k);
    if (!g) { g = new THREE.SphereGeometry(r, ws, hs); this.geom.set(k, g); }
    return g;
  }
  private cyl(r: number, h: number, seg = 16): THREE.BufferGeometry {
    const k = `c${r},${h},${seg}`;
    let g = this.geom.get(k);
    if (!g) { g = new THREE.CylinderGeometry(r, r, h, seg); this.geom.set(k, g); }
    return g;
  }
  private std(color: string, opts: Partial<THREE.MeshStandardMaterialParameters> = {}): THREE.MeshStandardMaterial {
    const m = new THREE.MeshStandardMaterial({ color, roughness: 0.85, metalness: 0.05, ...opts });
    this.mats.add(m);
    return m;
  }
  private mesh(g: THREE.BufferGeometry, m: THREE.Material, x = 0, y = 0, z = 0): THREE.Mesh {
    const me = new THREE.Mesh(g, m);
    me.position.set(x, y, z);
    return me;
  }
  private shadow(scale: number, x: number, z: number, opacity: number): THREE.Mesh {
    const m = new THREE.MeshBasicMaterial({ map: this.shadowTex, transparent: true, opacity, depthWrite: false });
    this.mats.add(m);
    const me = new THREE.Mesh(this.box(1, 0.001, 1), m);
    me.scale.set(scale, 1, scale);
    me.position.set(x, 0.012, z);
    me.renderOrder = 1;
    return me;
  }

  applyPalette(p: FactoryPalette) {
    this.palette = p;
    this.scene.background = new THREE.Color(p.bg);
    this.hemi.color.set(p.bright ? 0xffffff : 0x334155);
    this.hemi.groundColor.set(p.bright ? 0xd8dde6 : 0x0b0d11);
    this.hemi.intensity = p.bright ? 1.1 : 0.5;
    this.rimLight.color.set(p.accent);
    this.fillLight.color.set(p.bright ? 0xbfd8ff : 0x3b82f6);
    if (this.floorMesh) (this.floorMesh.material as THREE.MeshStandardMaterial).color.set(p.floor);
    else {
      const fm = this.std(p.floor, { roughness: 0.95 });
      this.floorMesh = this.mesh(this.box(200, 0.1, 200), fm, 0, -0.05, 0);
      this.scene.add(this.floorMesh);
    }
    for (const role of ["review", "inspect", "accept"] as Role[]) {
      const a = this.stations[role];
      if (a) this.drawLabel(a, role);
    }
    this.drawMachineScreen();
    this.drawSigns();
    this.cmdDirty = true;
  }

  applyParams(p: FactoryParams) {
    const prevQ = this.params.quality;
    this.params = { ...p };
    this.keyLight.intensity = 1.4 * p.light;
    this.rimLight.intensity = 1.0 * p.light;
    this.fillLight.intensity = 0.5 * p.light;
    if (p.quality !== prevQ) this.applyQuality();
  }

  private applyQuality() {
    const q = this.params.quality;
    const cap = q === "low" ? 1 : q === "med" ? 1.5 : 2;
    this.renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, cap));
    this.resize();
  }

  setRunning(b: boolean) {
    this.active = b;
    if (!b) this.settleDone();
    this.cmdDirty = true;
  }

  private settleDone() {
    // 暂停/会话空闲时只让已经完成的任务落垛。还在跑的任务一律停在原地：切会话、
    // 面板收起再回来、两轮之间短暂 idle，都不该让它退回排单桌重新取货。
    let changed = false;
    for (const j of this.jobs.values()) {
      if (j.status !== "done" || j.boxState === "pile") continue;
      // lift/drop 已经在落垛途中，槽位早已分好；其余状态此刻才补一个。
      if (j.boxState !== "lift" && j.boxState !== "drop") j.pileSlot = this.pileCount++;
      if (this.robot.carryId === j.id) this.sendRobotHome();
      j.boxState = "pile";
      j.box.position.copy(this.pileSlotPos(j.pileSlot));
      j.queued = false;
      j.t = 0;
      changed = true;
    }
    if (changed) {
      this.drawSigns();
      this.cmdDirty = true;
    }
  }

  // ---- layout helpers ----
  private grabZ(): number {
    return DECK_BACK_Z + this.tableRows * 0.6 + 0.4 + 0.5;
  }
  private shelfSlotPos(index: number): THREE.Vector3 {
    const col = index % SHELF_COLS;
    const row = Math.floor(index / SHELF_COLS);
    return new THREE.Vector3(TABLE_X - 0.9 + col * 0.6, 0.9, DECK_BACK_Z + 0.5 + row * 0.6);
  }
  private pileSlotPos(slot: number): THREE.Vector3 {
    const col = slot % 2;
    const row = Math.floor(slot / 2) % 3;
    const layer = Math.floor(slot / 6);
    return new THREE.Vector3(PILE_X + col * 0.62, 0.2 + layer * 0.36, PILE_Z - 0.62 + row * 0.62);
  }

  private computePath() {
    const pts: THREE.Vector3[] = [];
    const P = (x: number, z: number) => pts.push(new THREE.Vector3(x, BELT_Y, z));
    P(-1.2, 0);
    P(0, 0);
    P(SPACING, 0);
    P(SPACING + 0.1, 0);
    P(SPACING + 0.1, ROW_GAP);
    P(SPACING, ROW_GAP);
    P(0, ROW_GAP);
    P(-0.1, ROW_GAP);
    P(-0.1, ROW_GAP * 2);
    P(0, ROW_GAP * 2);
    P(SPACING, ROW_GAP * 2);
    P(SPACING + 1.0, ROW_GAP * 2);
    this.pathPts = pts;
    this.pathCum = [0];
    for (let i = 1; i < pts.length; i++) {
      this.pathCum.push(this.pathCum[i - 1] + Math.hypot(pts[i].x - pts[i - 1].x, pts[i].z - pts[i - 1].z));
    }
    this.pathTotal = this.pathCum[this.pathCum.length - 1];
    this.sReview = this.sAt(REVIEW_PT.x, REVIEW_PT.z);
    this.sInspect = this.sAt(INSPECT_PT.x, INSPECT_PT.z);
    this.sAccept = this.pathTotal - 0.35;
  }

  private sAt(x: number, z: number): number {
    for (let i = 1; i < this.pathPts.length; i++) {
      const a = this.pathPts[i - 1];
      const b = this.pathPts[i];
      const len = Math.hypot(b.x - a.x, b.z - a.z);
      if (len < 1e-6) continue;
      const t = ((x - a.x) * (b.x - a.x) + (z - a.z) * (b.z - a.z)) / (len * len);
      if (t >= -0.001 && t <= 1.001) {
        const px = a.x + (b.x - a.x) * t;
        const pz = a.z + (b.z - a.z) * t;
        if (Math.hypot(px - x, pz - z) < 0.05) return this.pathCum[i - 1] + len * Math.min(1, Math.max(0, t));
      }
    }
    return 0;
  }

  private pointAt(s: number): THREE.Vector3 {
    const ss = Math.min(Math.max(0, s), this.pathTotal);
    let i = 1;
    while (i < this.pathCum.length - 1 && this.pathCum[i] < ss) i++;
    const a = this.pathPts[i - 1];
    const b = this.pathPts[i];
    const seg = this.pathCum[i] - this.pathCum[i - 1] || 1;
    const k = (ss - this.pathCum[i - 1]) / seg;
    return new THREE.Vector3(a.x + (b.x - a.x) * k, BELT_Y, a.z + (b.z - a.z) * k);
  }

  // ---- belt ----
  private makeBeltTexture(horiz: boolean): THREE.CanvasTexture {
    const c = document.createElement("canvas");
    c.width = c.height = 128;
    const g = c.getContext("2d")!;
    g.fillStyle = "#3a4150";
    g.fillRect(0, 0, 128, 128);
    // 条纹必须垂直于滚动轴：横段滚 u、竖段滚 v，否则该段看不出传送。
    g.fillStyle = "#4a5264";
    for (let i = 0; i < 4; i++) {
      if (horiz) g.fillRect(i * 32 + 6, 0, 12, 128);
      else g.fillRect(0, i * 32 + 6, 128, 12);
    }
    g.fillStyle = "#2c3240";
    for (let i = 0; i < 4; i++) {
      if (horiz) g.fillRect(i * 32, 0, 3, 128);
      else g.fillRect(0, i * 32, 128, 3);
    }
    const tex = new THREE.CanvasTexture(c);
    tex.wrapS = tex.wrapT = THREE.RepeatWrapping;
    return tex;
  }

  private addBeltSegment(a: THREE.Vector3, b: THREE.Vector3) {
    const horiz = Math.abs(b.x - a.x) > Math.abs(b.z - a.z);
    const len = horiz ? Math.abs(b.x - a.x) : Math.abs(b.z - a.z);
    const cx = (a.x + b.x) / 2;
    const cz = (a.z + b.z) / 2;
    const base = horiz ? this.beltTexH : this.beltTexV;
    const tex = base.clone();
    tex.needsUpdate = true;
    tex.repeat.set(horiz ? len / 0.8 : 1, horiz ? 1 : len / 0.8);
    const sign = horiz ? Math.sign(b.x - a.x) || 1 : Math.sign(b.z - a.z) || 1;
    this.beltTexs.push({ tex, horiz, sign });
    const beltMat = this.std("#ffffff", { map: tex, roughness: 0.9 });
    const frameMat = this.std("#e8ebf0", { roughness: 0.6, metalness: 0.2 });
    const legMat = this.std("#9aa3b2", { roughness: 0.5, metalness: 0.4 });
    const beltW = 0.86;
    const frameW = 1.0;
    const g = new THREE.Group();
    g.add(this.mesh(this.box(horiz ? len + 0.16 : frameW, 0.16, horiz ? frameW : len + 0.16), frameMat, cx, BELT_Y - 0.1, cz));
    g.add(this.mesh(this.box(horiz ? len + 0.16 : beltW, 0.06, horiz ? beltW : len + 0.16), beltMat, cx, BELT_Y, cz));
    const legH = BELT_Y - 0.18;
    for (const e of [a, b]) {
      if (horiz) {
        g.add(this.mesh(this.box(0.09, legH, 0.09), legMat, e.x, legH / 2, cz - 0.4));
        g.add(this.mesh(this.box(0.09, legH, 0.09), legMat, e.x, legH / 2, cz + 0.4));
      } else {
        g.add(this.mesh(this.box(0.09, legH, 0.09), legMat, cx - 0.4, legH / 2, e.z));
        g.add(this.mesh(this.box(0.09, legH, 0.09), legMat, cx + 0.4, legH / 2, e.z));
      }
    }
    this.lineGroup.add(g);
  }

  private buildBelt() {
    this.computePath();
    this.beltTexH = this.makeBeltTexture(true);
    this.beltTexV = this.makeBeltTexture(false);
    for (let i = 1; i < this.pathPts.length; i++) this.addBeltSegment(this.pathPts[i - 1], this.pathPts[i]);
  }

  // ---- order table (single) ----
  private buildTable(n: number) {
    this.tableGroup.clear();
    this.tableRows = Math.max(1, Math.ceil(n / SHELF_COLS));
    const rows = this.tableRows;
    const deckW = SHELF_COLS * 0.6 + 0.4;
    const deckD = rows * 0.6 + 0.4;
    const cz = DECK_BACK_Z + deckD / 2;
    const white = this.std("#f4f6f8", { roughness: 0.7 });
    const legMat = this.std("#9aa3b2", { roughness: 0.5, metalness: 0.4 });
    this.tableGroup.add(this.mesh(this.box(deckW, 0.12, deckD), white, TABLE_X, 0.84, cz));
    this.tableGroup.add(this.mesh(this.box(deckW - 0.2, 0.5, deckD - 0.2), this.std("#dfe4ea"), TABLE_X, 0.55, cz));
    for (const dx of [-deckW / 2 + 0.15, deckW / 2 - 0.15]) {
      for (const dz of [-deckD / 2 + 0.15, deckD / 2 - 0.15]) {
        this.tableGroup.add(this.mesh(this.box(0.1, 0.78, 0.1), legMat, TABLE_X + dx, 0.39, cz + dz));
      }
    }
    this.tableGroup.add(this.shadow(deckW + 0.5, TABLE_X, cz, 0.5));
    this.drawSigns();
  }

  private buildPile() {
    const wood = this.std("#cfe3d2", { roughness: 0.9 });
    const px = PILE_X + 0.31;
    this.lineGroup.add(this.mesh(this.box(1.7, 0.1, 2.1), wood, px, 0.05, PILE_Z));
    for (let i = 0; i < 3; i++) {
      this.lineGroup.add(this.mesh(this.box(1.7, 0.06, 0.18), this.std("#b3cfb9"), px, 0.13, PILE_Z - 0.8 + i * 0.8));
    }
    this.lineGroup.add(this.shadow(2.3, px, PILE_Z, 0.45));
    const c = document.createElement("canvas");
    c.width = 512;
    c.height = 128;
    this.acceptSignTex = new THREE.CanvasTexture(c);
    const sm = new THREE.SpriteMaterial({ map: this.acceptSignTex, transparent: true, depthWrite: false });
    this.mats.add(sm);
    this.acceptSign = new THREE.Sprite(sm);
    this.acceptSign.scale.set(1.6, 0.4, 1);
    // 标牌立在垛前地面高度：吊在垛上方会碰验收员标牌，贴垛前又挡货物。
    this.acceptSign.position.set(px, 0.95, PILE_Z + 1.5);
    this.lineGroup.add(this.acceptSign);
    // 排单桌墙贴标语：背墙上固定一张，文字自适应不溢出。
    const frameMat = this.std("#e8ebf0", { roughness: 0.6, metalness: 0.2 });
    this.lineGroup.add(this.mesh(this.box(2.3, 0.66, 0.06), frameMat, TABLE_X, 2.85, BACK_WALL_Z + WALL_T / 2 + 0.02));
    const tc = document.createElement("canvas");
    tc.width = 512;
    tc.height = 128;
    this.tableTex = new THREE.CanvasTexture(tc);
    const plaqueMat = new THREE.MeshBasicMaterial({ map: this.tableTex, transparent: true, toneMapped: false });
    this.mats.add(plaqueMat);
    const plane = new THREE.Mesh(new THREE.PlaneGeometry(2.2, 0.56), plaqueMat);
    plane.position.set(TABLE_X, 2.85, BACK_WALL_Z + WALL_T / 2 + 0.09);
    this.lineGroup.add(plane);
  }

  private buildWalls() {
    const p = this.palette;
    const wallMat = this.std(p.bright ? "#eef1f5" : "#1c2330", { roughness: 0.95 });
    const trimMat = this.std(p.accent, { roughness: 0.6 });
    const winMat = this.std(p.bright ? "#cfe6ff" : "#27436b", { roughness: 0.3, emissive: p.bright ? "#9cc4ee" : "#1a3550", emissiveIntensity: 0.35 });
    const winFrame = this.std("#ffffff", { roughness: 0.6 });
    const backW = ROOM_RIGHT_X - WALL_LEFT_X;
    const backCx = (ROOM_RIGHT_X + WALL_LEFT_X) / 2;
    this.lineGroup.add(this.mesh(this.box(backW, WALL_H, WALL_T), wallMat, backCx, WALL_H / 2, BACK_WALL_Z));
    this.lineGroup.add(this.mesh(this.box(backW, 0.12, WALL_T + 0.06), trimMat, backCx, 0.06, BACK_WALL_Z));
    for (let wx = WALL_LEFT_X + 1.2; wx < ROOM_RIGHT_X - 1.0; wx += 2.6) {
      if (Math.abs(wx - TABLE_X) < 1.9) continue;
      this.lineGroup.add(this.mesh(this.box(1.5, 1.1, 0.08), winFrame, wx, 2.3, BACK_WALL_Z + WALL_T / 2 + 0.02));
      this.lineGroup.add(this.mesh(this.box(1.34, 0.94, 0.06), winMat, wx, 2.3, BACK_WALL_Z + WALL_T / 2 + 0.06));
      this.lineGroup.add(this.mesh(this.box(0.05, 0.94, 0.07), winFrame, wx, 2.3, BACK_WALL_Z + WALL_T / 2 + 0.07));
    }
    const sideLen = 13.6;
    const sideCz = BACK_WALL_Z + sideLen / 2;
    this.lineGroup.add(this.mesh(this.box(WALL_T, WALL_H, sideLen), wallMat, WALL_LEFT_X, WALL_H / 2, sideCz));
    this.lineGroup.add(this.mesh(this.box(WALL_T + 0.06, 0.12, sideLen), trimMat, WALL_LEFT_X, 0.06, sideCz));
    for (let wz = BACK_WALL_Z + 1.6; wz < BACK_WALL_Z + sideLen - 1.0; wz += 2.6) {
      // 左墙恒在相机远侧，只开内侧窗。
      this.lineGroup.add(this.mesh(this.box(0.08, 1.1, 1.5), winFrame, WALL_LEFT_X + WALL_T / 2 + 0.02, 2.3, wz));
      this.lineGroup.add(this.mesh(this.box(0.06, 0.94, 1.34), winMat, WALL_LEFT_X + WALL_T / 2 + 0.06, 2.3, wz));
    }
  }

  // ---- actors ----
  private makeActor(collar: string, withLabel: boolean): Actor {
    const group = new THREE.Group();
    const dark = this.std("#20242c", { roughness: 0.6 });
    const body = this.mesh(this.sphere(0.34), dark, 0, 0.66, 0);
    body.scale.set(1, 1.15, 0.9);
    group.add(body);
    const head = new THREE.Group();
    head.position.set(0, 1.06, 0);
    const skull = this.mesh(this.sphere(0.26), dark);
    skull.scale.set(1, 1.05, 0.95);
    head.add(skull);
    const hornGeo = new THREE.ConeGeometry(0.07, 0.24, 10);
    const hornL = new THREE.Mesh(hornGeo, dark);
    hornL.position.set(-0.14, 0.24, 0);
    hornL.rotation.z = 0.35;
    const hornR = new THREE.Mesh(hornGeo, dark);
    hornR.position.set(0.14, 0.24, 0);
    hornR.rotation.z = -0.35;
    head.add(hornL, hornR);
    const eyeMat = this.std("#ffffff", { emissive: "#ffffff", emissiveIntensity: 0.6, roughness: 0.3 });
    head.add(this.mesh(this.sphere(0.045, 8, 8), eyeMat, -0.09, 0.03, 0.22));
    head.add(this.mesh(this.sphere(0.045, 8, 8), eyeMat, 0.09, 0.03, 0.22));
    group.add(head);
    const collarMat = this.std(collar, { emissive: collar, emissiveIntensity: 0.15, roughness: 0.45 });
    const collarRing = new THREE.Mesh(new THREE.TorusGeometry(0.24, 0.07, 10, 20), collarMat);
    collarRing.rotation.x = Math.PI / 2;
    collarRing.position.y = 0.92;
    group.add(collarRing);
    const armGeo = this.sphere(0.11);
    const armL = this.mesh(armGeo, dark, -0.32, 0.8, 0.14);
    armL.scale.set(1, 1.5, 1);
    const armR = this.mesh(armGeo, dark, 0.32, 0.8, 0.14);
    armR.scale.set(1, 1.5, 1);
    group.add(armL, armR);
    let zz: THREE.Sprite | null = null;
    if (withLabel) {
      const zc = document.createElement("canvas");
      zc.width = zc.height = 128;
      const zg = zc.getContext("2d")!;
      zg.font = "bold 72px sans-serif";
      zg.fillStyle = "#94a3b8";
      zg.textAlign = "center";
      zg.textBaseline = "middle";
      zg.fillText("z", 64, 70);
      zg.font = "bold 44px sans-serif";
      zg.fillText("z", 96, 34);
      const zt = new THREE.CanvasTexture(zc);
      const zm = new THREE.SpriteMaterial({ map: zt, transparent: true, depthWrite: false });
      this.mats.add(zm);
      zz = new THREE.Sprite(zm);
      zz.scale.set(0.5, 0.5, 1);
      zz.position.set(0.35, 1.5, 0);
      zz.visible = false;
      group.add(zz);
    }
    group.add(this.shadow(1.2, 0, 0, 0.5));
    let label: THREE.Sprite | null = null;
    let labelTex: THREE.CanvasTexture | null = null;
    if (withLabel) {
      const c = document.createElement("canvas");
      c.width = 1024;
      c.height = 256;
      labelTex = new THREE.CanvasTexture(c);
      const lm = new THREE.SpriteMaterial({ map: labelTex, transparent: true, depthWrite: false });
      this.mats.add(lm);
      label = new THREE.Sprite(lm);
      label.scale.set(2.0, 0.5, 1);
      label.position.set(0, 1.95, 0);
      group.add(label);
    }
    return { group, body, head, armL, armR, collarMat, zz, label, labelTex, phase: Math.random() * Math.PI * 2 };
  }

  private makeTextSprite(text: string, color: string, scale: number): THREE.Sprite {
    const c = document.createElement("canvas");
    c.width = 512;
    c.height = 128;
    const g = c.getContext("2d")!;
    g.scale(2, 2);
    g.fillStyle = "rgba(255,255,255,0.92)";
    roundRect(g, 38, 8, 180, 48, 24);
    g.fill();
    g.strokeStyle = color;
    g.lineWidth = 3;
    roundRect(g, 38, 8, 180, 48, 24);
    g.stroke();
    g.font = "bold 30px sans-serif";
    g.textAlign = "center";
    g.textBaseline = "middle";
    g.fillStyle = color;
    g.fillText(text, 128, 33);
    const tex = new THREE.CanvasTexture(c);
    const m = new THREE.SpriteMaterial({ map: tex, transparent: true, depthWrite: false });
    this.mats.add(m);
    const s = new THREE.Sprite(m);
    s.scale.set(scale, scale / 4, 1);
    return s;
  }

  private buildStations() {
    const white = this.std("#f4f6f8", { roughness: 0.7 });
    const legMat = this.std("#9aa3b2", { roughness: 0.5, metalness: 0.4 });
    const dark = this.std("#20242c", { roughness: 0.6 });

    // 起点审核员 + 审核小桌（盖章台）。
    const reviewer = this.makeActor("#3b82f6", true);
    reviewer.group.position.set(-0.9, 0, -1.1);
    this.actorGroup.add(reviewer.group);
    this.stations.review = reviewer;
    const rd = new THREE.Group();
    rd.add(this.mesh(this.box(0.9, 0.08, 0.6), white, 0, 0.72, 0));
    for (const dx of [-0.36, 0.36]) for (const dz of [-0.22, 0.22]) rd.add(this.mesh(this.box(0.07, 0.7, 0.07), legMat, dx, 0.35, dz));
    rd.add(this.mesh(this.box(0.4, 0.02, 0.3), this.std("#ffffff"), -0.1, 0.77, 0));
    rd.add(this.mesh(this.cyl(0.06, 0.12, 10), this.std("#ef4444", { roughness: 0.5 }), 0.25, 0.82, 0.1));
    rd.position.set(0.05, 0, -1.1);
    rd.add(this.shadow(1.2, 0, 0, 0.4));
    this.actorGroup.add(rd);

    // 中段检测员 + 检测机（机器在带后，扫描臂伸到带面上方）。
    const inspector = this.makeActor("#a855f7", true);
    inspector.group.position.set(1.3, 0, 2.85);
    this.actorGroup.add(inspector.group);
    this.stations.inspect = inspector;
    const mg = new THREE.Group();
    mg.add(this.mesh(this.box(1.5, 0.8, 1.0), white, 0, 0.4, 0));
    mg.add(this.mesh(this.box(1.6, 0.08, 1.1), this.std("#dfe4ea"), 0, 0.84, 0));
    mg.add(this.mesh(this.box(0.16, 0.7, 0.16), dark, -0.55, 1.2, -0.3));
    this.piston = this.mesh(this.box(0.5, 0.3, 0.5), this.std(this.palette.accent, { roughness: 0.45 }), 0, 1.3, -0.15);
    mg.add(this.piston);
    const sc = document.createElement("canvas");
    sc.width = 512;
    sc.height = 288;
    this.machineScreenTex = new THREE.CanvasTexture(sc);
    this.machineScreenMat = this.std("#10141c", { emissive: "#ffffff", emissiveMap: this.machineScreenTex, emissiveIntensity: 0.5, roughness: 0.4 });
    mg.add(this.mesh(this.box(1.1, 0.62, 0.06), dark, 0, 1.25, -0.53));
    mg.add(this.mesh(this.box(1.0, 0.52, 0.02), this.machineScreenMat, 0, 1.25, -0.57));
    // 扫描臂：从机身伸向传送带上方，检测时扫描头发光下压。
    mg.add(this.mesh(this.box(0.12, 0.12, 0.75), legMat, 0, 1.26, -0.85));
    this.scanMat = this.std("#22c55e", { emissive: "#22c55e", emissiveIntensity: 0.25, roughness: 0.4 });
    this.scanHead = this.mesh(this.box(0.34, 0.16, 0.34), this.scanMat, 0, 1.18, -1.05);
    mg.add(this.scanHead);
    const mLabel = this.makeTextSprite("检测机", "#7c3aed", 1.2);
    // 铭牌立在台面靠相机一侧的前沿：放远侧会被活塞与屏幕挡住。
    mLabel.position.set(0, 0.98, 0.42);
    mg.add(mLabel);
    mg.position.set(INSPECT_PT.x, 0, ROW_GAP + 1.05);
    mg.add(this.shadow(2.0, 0, 0, 0.5));
    this.actorGroup.add(mg);

    // 尾部验收员 + 验收小桌。
    const acceptor = this.makeActor("#22c55e", true);
    acceptor.group.position.set(3.7, 0, 6.65);
    this.actorGroup.add(acceptor.group);
    this.stations.accept = acceptor;
    const ad = new THREE.Group();
    ad.add(this.mesh(this.box(0.9, 0.08, 0.6), white, 0, 0.72, 0));
    for (const dx of [-0.36, 0.36]) for (const dz of [-0.22, 0.22]) ad.add(this.mesh(this.box(0.07, 0.7, 0.07), legMat, dx, 0.35, dz));
    ad.add(this.mesh(this.box(0.34, 0.03, 0.44), this.std("#ffffff"), 0, 0.77, 0));
    ad.add(this.mesh(this.box(0.2, 0.04, 0.1), this.std("#22c55e"), 0, 0.79, -0.12));
    ad.position.set(2.7, 0, 6.5);
    ad.add(this.shadow(1.2, 0, 0, 0.4));
    this.actorGroup.add(ad);

    for (const role of ["review", "inspect", "accept"] as Role[]) this.drawLabel(this.stations[role], role);
    this.drawMachineScreen();
  }

  private buildRobot() {
    const g = new THREE.Group();
    const white = this.std("#f4f6f8", { roughness: 0.55 });
    const dark = this.std("#20242c", { roughness: 0.6 });
    const accent = this.std(this.palette.accent, { roughness: 0.45 });
    g.add(this.mesh(this.box(0.5, 0.44, 0.46), white, 0, 0.5, 0));
    g.add(this.mesh(this.box(0.52, 0.1, 0.48), accent, 0, 0.3, 0));
    g.add(this.mesh(this.box(0.42, 0.2, 0.05), dark, 0, 0.62, 0.24));
    const eyeMat = this.std("#7dd3fc", { emissive: "#7dd3fc", emissiveIntensity: 0.9, roughness: 0.3 });
    g.add(this.mesh(this.box(0.08, 0.06, 0.02), eyeMat, -0.1, 0.63, 0.27));
    g.add(this.mesh(this.box(0.08, 0.06, 0.02), eyeMat, 0.1, 0.63, 0.27));
    g.add(this.mesh(this.cyl(0.02, 0.24, 8), dark, 0.16, 0.86, -0.1));
    const tipMat = this.std("#f59e0b", { emissive: "#f59e0b", emissiveIntensity: 0.8, roughness: 0.3 });
    g.add(this.mesh(this.sphere(0.05, 10, 8), tipMat, 0.16, 1.0, -0.1));
    g.add(this.mesh(this.box(0.12, 0.22, 0.52), dark, -0.29, 0.2, 0));
    g.add(this.mesh(this.box(0.12, 0.22, 0.52), dark, 0.29, 0.2, 0));
    // 货叉：朝前（本地 +z）托盒。
    g.add(this.mesh(this.box(0.4, 0.05, 0.3), accent, 0, 0.36, 0.36));
    g.add(this.mesh(this.box(0.06, 0.04, 0.34), dark, -0.12, 0.4, 0.4));
    g.add(this.mesh(this.box(0.06, 0.04, 0.34), dark, 0.12, 0.4, 0.4));
    g.add(this.shadow(1.1, 0, 0, 0.5));
    g.position.set(ROBOT_LANE_X, 0, 0);
    g.rotation.y = Math.PI / 2;
    this.actorGroup.add(g);
    this.robot = { group: g, eyeMat, tipMat, mode: "home", path: [], pathIdx: 0, t: 0, carryId: null };
  }

  private buildCommand() {
    const g = new THREE.Group();
    g.position.set(CMD_X, 0, CMD_Z);
    g.rotation.y = CMD_ROT;
    const dark = this.std("#20242c", { roughness: 0.6 });
    const frameMat = this.std("#e8ebf0", { roughness: 0.55, metalness: 0.2 });
    g.add(this.mesh(this.box(3.6, 2.2, 0.14), dark, 0, 1.95, 0));
    g.add(this.mesh(this.box(3.7, 0.12, 0.2), frameMat, 0, 3.1, 0));
    g.add(this.mesh(this.box(0.18, 0.9, 0.18), frameMat, -1.5, 0.45, 0));
    g.add(this.mesh(this.box(0.18, 0.9, 0.18), frameMat, 1.5, 0.45, 0));
    g.add(this.mesh(this.box(0.7, 0.08, 0.5), frameMat, -1.5, 0.04, 0));
    g.add(this.mesh(this.box(0.7, 0.08, 0.5), frameMat, 1.5, 0.04, 0));
    const c = document.createElement("canvas");
    c.width = 1024;
    c.height = 600;
    this.cmdTex = new THREE.CanvasTexture(c);
    const screenMat = new THREE.MeshBasicMaterial({ map: this.cmdTex, toneMapped: false });
    this.mats.add(screenMat);
    const screen = new THREE.Mesh(new THREE.PlaneGeometry(3.4, 2.0), screenMat);
    screen.position.set(0, 1.95, 0.08);
    g.add(screen);
    const glowMat = this.std(this.palette.accent, { emissive: this.palette.accent, emissiveIntensity: 0.5, roughness: 0.4 });
    g.add(this.mesh(this.box(3.6, 0.05, 0.05), glowMat, 0, 0.82, 0.08));
    g.add(this.shadow(4.0, 0, 0, 0.45));
    this.actorGroup.add(g);

    // 屏前三席指挥员：沿大屏本地坐标排成一条直线，座椅互相平行、正对大屏，不做弧形围坐。
    const cosS = Math.cos(CMD_ROT);
    const sinS = Math.sin(CMD_ROT);
    const collars = ["#eab308", "#ef4444", "#14b8a6"];
    const seats: { x: number; z: number; collar: string }[] = CMD_SEAT_LXS.map((lx, i) => ({
      x: CMD_X + lx * cosS + CMD_SEAT_LZ * sinS,
      z: CMD_Z - lx * sinS + CMD_SEAT_LZ * cosS,
      collar: collars[i],
    }));
    const white = this.std("#f4f6f8", { roughness: 0.7 });
    const legMat = this.std("#9aa3b2", { roughness: 0.5, metalness: 0.4 });
    for (const s of seats) {
      const a = this.makeActor(s.collar, false);
      a.group.position.set(s.x, 0, s.z);
      a.group.rotation.y = CMD_ROT + Math.PI;
      a.body.position.y = 0.56;
      a.head.position.y = 0.96;
      a.armL.position.set(-0.3, 0.72, 0.16);
      a.armR.position.set(0.3, 0.72, 0.16);
      a.group.add(this.mesh(this.cyl(0.3, 0.08, 14), this.std("#dfe4ea"), 0, 0.42, 0));
      a.group.add(this.mesh(this.cyl(0.06, 0.4, 10), legMat, 0, 0.2, 0));
      this.actorGroup.add(a.group);
      this.commanders.push(a);
      const fx = Math.sin(a.group.rotation.y);
      const fz = Math.cos(a.group.rotation.y);
      const desk = new THREE.Group();
      desk.position.set(s.x + fx * 0.62, 0, s.z + fz * 0.62);
      desk.rotation.y = a.group.rotation.y;
      desk.add(this.mesh(this.box(1.05, 0.07, 0.55), white, 0, 0.7, 0));
      desk.add(this.mesh(this.box(0.95, 0.55, 0.45), this.std("#dfe4ea"), 0, 0.4, 0));
      const miniMat = this.std("#10141c", { emissive: this.palette.accent, emissiveIntensity: 0.55, roughness: 0.4 });
      const mini = this.mesh(this.box(0.5, 0.32, 0.04), miniMat, 0, 0.92, -0.12);
      mini.rotation.x = -0.15;
      desk.add(mini);
      desk.add(this.shadow(1.4, 0, 0, 0.4));
      this.actorGroup.add(desk);
    }
    this.drawCommand();
  }

  // ---- text ----
  private statusColor(st: FactoryStatus): string {
    const p = this.palette;
    if (st === "done") return p.ok;
    if (st === "running") return p.accent;
    if (st === "waiting" || st === "blocked") return p.warn;
    return p.faint;
  }

  private occupant(state: BoxState): Job | undefined {
    for (const j of this.jobs.values()) if (j.boxState === state) return j;
    return undefined;
  }

  private drawLabel(a: Actor, role: Role) {
    if (!a.labelTex) return;
    const c = a.labelTex.image as HTMLCanvasElement;
    const g = c.getContext("2d")!;
    const p = this.palette;
    g.setTransform(2, 0, 0, 2, 0, 0);
    g.clearRect(0, 0, 512, 128);
    const roleName = role === "review" ? "审核" : role === "inspect" ? "检测" : "验收";
    const state: BoxState = role === "review" ? "review" : role === "inspect" ? "inspect" : "accept";
    const j = this.occupant(state);
    const col = role === "review" ? "#3b82f6" : role === "inspect" ? "#a855f7" : "#22c55e";
    g.fillStyle = p.bright ? "rgba(255,255,255,0.92)" : "rgba(18,24,36,0.92)";
    roundRect(g, 8, 24, 496, 80, 20);
    g.fill();
    g.lineWidth = 5;
    g.strokeStyle = col;
    roundRect(g, 8, 24, 496, 80, 20);
    g.stroke();
    g.fillStyle = col;
    g.font = "bold 40px sans-serif";
    g.textAlign = "left";
    g.textBaseline = "middle";
    g.fillText(roleName, 32, 64);
    g.fillStyle = p.bright ? "#334155" : "#e2e8f0";
    g.font = "34px sans-serif";
    let subject = j ? j.subject : "待命";
    if (subject.length > 12) subject = subject.slice(0, 12) + "…";
    g.fillText(subject, 130, 64);
    a.labelTex.needsUpdate = true;
  }

  private drawMachineScreen() {
    if (!this.machineScreenTex) return;
    const c = this.machineScreenTex.image as HTMLCanvasElement;
    const g = c.getContext("2d")!;
    const p = this.palette;
    g.setTransform(2, 0, 0, 2, 0, 0);
    g.fillStyle = "#0c1118";
    g.fillRect(0, 0, 256, 144);
    const j = this.occupant("inspect");
    g.fillStyle = j ? "#16233a" : "#101826";
    roundRect(g, 12, 12, 232, 120, 8);
    g.fill();
    g.fillStyle = j ? p.accent : "#334155";
    roundRect(g, 12, 12, 232, 20, 8);
    g.fill();
    g.fillStyle = "#ffffff";
    g.font = "bold 30px sans-serif";
    g.textAlign = "center";
    g.textBaseline = "middle";
    g.fillText(j ? "检测中" : "待机", 128, 62);
    g.fillStyle = "#94a3b8";
    g.font = "18px sans-serif";
    let subject = j ? j.subject : "等待来料";
    if (subject.length > 10) subject = subject.slice(0, 10) + "…";
    g.fillText(subject, 128, 100);
    this.machineScreenTex.needsUpdate = true;
    this.machineScreenMat.emissiveIntensity = j ? 0.7 : 0.25;
  }

  private drawSigns() {
    const p = this.palette;
    let shelfN = 0;
    let acceptN = 0;
    for (const j of this.jobs.values()) {
      if (j.boxState === "shelf") shelfN++;
      if (j.boxState === "pile") acceptN++;
    }
    const paint = (tex: THREE.CanvasTexture, text: string, col: string) => {
      const c = tex.image as HTMLCanvasElement;
      const g = c.getContext("2d")!;
      g.setTransform(2, 0, 0, 2, 0, 0);
      g.clearRect(0, 0, 256, 64);
      g.fillStyle = p.bright ? "rgba(255,255,255,0.95)" : "rgba(18,24,36,0.95)";
      roundRect(g, 4, 8, 248, 48, 12);
      g.fill();
      g.lineWidth = 3;
      g.strokeStyle = col;
      roundRect(g, 4, 8, 248, 48, 12);
      g.stroke();
      g.fillStyle = p.bright ? "#1f2937" : "#f1f5f9";
      g.textAlign = "center";
      g.textBaseline = "middle";
      let fs = 26;
      g.font = `bold ${fs}px sans-serif`;
      while (g.measureText(text).width > 236 && fs > 13) {
        fs--;
        g.font = `bold ${fs}px sans-serif`;
      }
      g.fillText(text, 128, 32);
      tex.needsUpdate = true;
    };
    if (this.tableTex) paint(this.tableTex, `生产排单 · 待生产 ${shelfN}`, p.warn);
    if (this.acceptSignTex) paint(this.acceptSignTex, `验收区 · 已验收 ${acceptN}`, p.ok);
  }

  private robotStatusText(): string {
    switch (this.robot.mode) {
      case "toTable": return "前往取货";
      case "grab": return "取货中";
      case "toStart": return "运送排单";
      case "place": return "上料中";
      case "return": return "返回待命";
      default: return "待命";
    }
  }

  private drawCommand() {
    const c = this.cmdTex.image as HTMLCanvasElement;
    const g = c.getContext("2d")!;
    const p = this.palette;
    g.setTransform(1, 0, 0, 1, 0, 0);
    g.fillStyle = "#0b1220";
    g.fillRect(0, 0, 1024, 600);
    g.fillStyle = "#101b30";
    g.fillRect(0, 0, 1024, 96);
    g.fillStyle = p.accent;
    g.fillRect(0, 92, 1024, 4);
    g.fillStyle = "#f8fafc";
    g.font = "bold 44px sans-serif";
    g.textAlign = "left";
    g.textBaseline = "middle";
    g.fillText("指挥中心", 36, 48);
    const blink = Math.floor(this.clock.elapsedTime * 2) % 2 === 0;
    g.fillStyle = blink ? "#ef4444" : "#7f1d1d";
    g.beginPath();
    g.arc(920, 48, 10, 0, Math.PI * 2);
    g.fill();
    g.fillStyle = "#94a3b8";
    g.font = "bold 26px sans-serif";
    g.fillText("LIVE", 944, 48);

    let shelfN = 0;
    let transitN = 0;
    let acceptN = 0;
    for (const j of this.jobs.values()) {
      if (j.boxState === "shelf") shelfN++;
      else if (j.boxState === "pile") acceptN++;
      else transitN++;
    }
    const stats: { label: string; n: number; col: string }[] = [
      { label: "待生产", n: shelfN, col: p.warn },
      { label: "在途", n: transitN, col: p.accent },
      { label: "已验收", n: acceptN, col: p.ok },
    ];
    stats.forEach((s, i) => {
      const x = 36 + i * 330;
      g.fillStyle = "#131f36";
      roundRect(g, x, 120, 300, 110, 14);
      g.fill();
      g.fillStyle = s.col;
      g.fillRect(x, 120, 8, 110);
      g.fillStyle = "#94a3b8";
      g.font = "26px sans-serif";
      g.fillText(s.label, x + 28, 152);
      g.fillStyle = "#f8fafc";
      g.font = "bold 52px sans-serif";
      g.fillText(String(s.n), x + 28, 198);
    });

    const total = this.jobs.size;
    const k = total > 0 ? acceptN / total : 0;
    g.fillStyle = "#94a3b8";
    g.font = "24px sans-serif";
    g.fillText(`生产进度 ${acceptN}/${total}`, 36, 268);
    g.fillStyle = "#131f36";
    roundRect(g, 36, 288, 952, 22, 11);
    g.fill();
    if (k > 0.005) {
      g.fillStyle = p.ok;
      roundRect(g, 36, 288, Math.max(22, 952 * k), 22, 11);
      g.fill();
    }

    g.fillStyle = "#131f36";
    roundRect(g, 36, 330, 952, 56, 12);
    g.fill();
    g.fillStyle = "#7dd3fc";
    g.font = "bold 26px sans-serif";
    g.fillText(`搬运机器人 · ${this.robotStatusText()}`, 56, 358);

    const list = [...this.jobs.values()].sort((a, b) => a.index - b.index).slice(0, 4);
    g.font = "24px sans-serif";
    if (list.length === 0) {
      g.fillStyle = "#64748b";
      g.fillText("暂无生产任务", 36, 430);
    }
    list.forEach((j, i) => {
      const y = 424 + i * 44;
      g.fillStyle = this.statusColor(j.status);
      g.beginPath();
      g.arc(48, y, 8, 0, Math.PI * 2);
      g.fill();
      g.fillStyle = "#cbd5e1";
      let subject = j.subject;
      if (subject.length > 26) subject = subject.slice(0, 26) + "…";
      g.fillText(subject, 72, y);
      g.fillStyle = "#64748b";
      g.textAlign = "right";
      const stName = j.status === "done" ? "已验收" : j.status === "running" ? "生产中" : j.status === "waiting" ? "排队中" : j.status === "blocked" ? "受阻" : "待排产";
      g.fillText(stName, 988, y);
      g.textAlign = "left";
    });
    this.cmdTex.needsUpdate = true;
    this.cmdDirty = false;
  }

  // ---- tasks ----
  setTasks(tasks: FactoryTask[], scope = this.scope) {
    const n = tasks.length;
    const switched = scope !== this.scope;
    if (switched) {
      // 换会话：先把上一条会话停在哪一步记下来，再清场；回来时按那份快照摆回。
      this.saveSnapshot();
      this.clearJobs();
      this.scope = scope;
    }
    const snap = switched && this.scope ? SNAPSHOTS.get(this.scope) : undefined;
    if (snap) this.pileCount = snap.pileCount;
    if (n !== this.lastN) {
      this.lastN = n;
      this.buildTable(n);
      this.fitCamera();
    }
    const seen = new Set<string>();
    tasks.forEach((t, i) => {
      seen.add(t.id);
      let j = this.jobs.get(t.id);
      let isNew = false;
      let restored = false;
      if (!j) {
        isNew = true;
        const box = this.makeBox();
        this.boxGroup.add(box);
        j = { id: t.id, index: i, status: t.status, subject: t.subject, box, boxState: "shelf", t: 0, s: 0, pileSlot: 0, liftFrom: new THREE.Vector3(), dropFrom: new THREE.Vector3(), queued: false };
        const cached = snap?.jobs.get(t.id);
        if (cached) {
          let st = cached.state;
          // 快照里机器人并没有拿着它（只是刚认领还没提起）就退回排单桌；
          // 正在抛落的两帧直接按已垛好算，没必要重播一段飞行。
          if (st === "carried" && snap!.robot.carryId !== t.id) st = "shelf";
          if (st === "lift" || st === "drop") st = "pile";
          j.boxState = st;
          j.t = cached.t;
          j.s = cached.s;
          j.pileSlot = cached.pileSlot;
          j.queued = cached.queued;
          restored = st === cached.state;
        }
        if (j.boxState === "carried" || j.boxState === "shelf") {
          // carried 的位置随后由机器人摆正；这里先放到它原本的排单位。
          j.box.position.copy(this.shelfSlotPos(i));
        } else {
          this.placeBoxForState(j);
        }
        this.jobs.set(t.id, j);
      }
      j.index = i;
      j.subject = t.subject;
      j.status = t.status;
      const active = t.status === "running" || t.status === "waiting";
      if (t.status === "done") {
        if (restored && j.boxState !== "pile") {
          // 离开期间完成的：直接落垛，不重播。停在验收岗的也一并落，不再等一次 1s 按压。
          if (this.robot.carryId === j.id) this.sendRobotHome();
          j.queued = false;
          j.t = 0;
          j.pileSlot = this.pileCount++;
          j.boxState = "pile";
          j.box.position.copy(this.pileSlotPos(j.pileSlot));
        } else if (j.boxState === "shelf" || j.boxState === "carried") {
          if (this.active && !isNew) {
            // 眼看着它完成的才走取货与全线流程；场景初次见到就已完成的（切会话、重挂载）直接落垛，不重播。
            j.queued = true;
          } else {
            j.pileSlot = this.pileCount++;
            j.boxState = "pile";
            j.box.position.copy(this.pileSlotPos(j.pileSlot));
            j.queued = false;
            if (this.robot.carryId === j.id) this.sendRobotHome();
          }
        }
      } else if (active) {
        if (j.boxState === "lift" || j.boxState === "pile") {
          // 已完成过的盒子又被重新打开：回到流水线从头走，这是真的状态变化，不是切会话。
          j.boxState = "shelf";
          j.box.position.copy(this.shelfSlotPos(i));
          j.queued = true;
        } else if (!restored && j.boxState === "shelf") {
          j.queued = true;
        }
        // 从快照恢复的任务留在它原来的工位（带上/检测/验收…），不重新取单。
      } else {
        if (j.boxState !== "shelf" && j.boxState !== "carried") {
          j.boxState = "shelf";
          j.box.position.copy(this.shelfSlotPos(i));
        }
        j.queued = false;
        if (this.robot.carryId === j.id) {
          j.boxState = "shelf";
          j.box.position.copy(this.shelfSlotPos(i));
          this.sendRobotHome();
        }
      }
    });
    for (const [id, j] of [...this.jobs]) {
      if (!seen.has(id)) {
        this.boxGroup.remove(j.box);
        this.jobs.delete(id);
        if (this.robot.carryId === id) this.robot.carryId = null;
      }
    }
    if (snap) this.restoreRobot(snap.robot);
    for (const role of ["review", "inspect", "accept"] as Role[]) this.drawLabel(this.stations[role], role);
    this.drawMachineScreen();
    this.drawSigns();
    this.cmdDirty = true;
  }

  // ---- snapshot ----
  private saveSnapshot() {
    if (!this.scope || !this.jobs.size) return;
    const r = this.robot;
    const jobs = new Map<string, JobSnapshot>();
    for (const [id, j] of this.jobs) {
      jobs.set(id, {
        state: j.boxState,
        t: j.t,
        s: j.s,
        pileSlot: j.pileSlot,
        // 刚被机器人认领、还没提起来的盒子 queued 已清零，恢复后要让它重新排队。
        queued: j.queued || (j.boxState === "shelf" && r.carryId === id),
      });
    }
    const snap: ScopeSnapshot = {
      jobs,
      robot: {
        mode: r.mode,
        carryId: r.carryId,
        t: r.t,
        pathIdx: r.pathIdx,
        path: r.path.map((p) => [p.x, p.y, p.z] as [number, number, number]),
        x: r.group.position.x,
        z: r.group.position.z,
        rot: r.group.rotation.y,
      },
      pileCount: this.pileCount,
    };
    // 重新插入以保持"最近的会话排在最后"，超出上限时丢最旧的一条。
    SNAPSHOTS.delete(this.scope);
    SNAPSHOTS.set(this.scope, snap);
    while (SNAPSHOTS.size > SNAPSHOT_LIMIT) {
      const oldest = SNAPSHOTS.keys().next().value;
      if (oldest === undefined) break;
      SNAPSHOTS.delete(oldest);
    }
  }

  private clearJobs() {
    for (const j of this.jobs.values()) this.boxGroup.remove(j.box);
    this.jobs.clear();
    const r = this.robot;
    r.carryId = null;
    r.mode = "home";
    r.path = [];
    r.pathIdx = 0;
    r.t = 0;
    r.group.position.set(ROBOT_LANE_X, 0, 0);
    r.group.rotation.y = Math.PI / 2;
    this.pileCount = 0;
  }

  private placeBoxForState(j: Job) {
    const m = j.box;
    switch (j.boxState) {
      case "shelf":
        m.position.copy(this.shelfSlotPos(j.index));
        break;
      case "review":
        m.position.set(REVIEW_PT.x, BELT_Y + 0.03, REVIEW_PT.z);
        break;
      case "belt": {
        const pt = this.pointAt(j.s);
        m.position.set(pt.x, BELT_Y + 0.03, pt.z);
        break;
      }
      case "inspect":
        m.position.set(INSPECT_PT.x, BELT_Y + 0.03, INSPECT_PT.z);
        break;
      case "accept":
        m.position.set(ACCEPT_PT.x, BELT_Y + 0.03, ACCEPT_PT.z);
        break;
      case "pile":
        m.position.copy(this.pileSlotPos(j.pileSlot));
        break;
      case "carried":
        m.position.copy(this.forkWorld());
        break;
      case "lift":
      case "drop":
        j.boxState = "pile";
        m.position.copy(this.pileSlotPos(j.pileSlot));
        break;
    }
  }

  private restoreRobot(s: RobotSnapshot) {
    const r = this.robot;
    const carried = s.carryId ? this.jobs.get(s.carryId) : null;
    // 只有盒子确实还在手上才恢复搬运路线；否则待命，盒子已按它的工位摆好。
    if (!carried || carried.boxState !== "carried") {
      r.carryId = null;
      r.mode = "home";
      r.path = [];
      r.pathIdx = 0;
      r.t = 0;
      r.group.position.set(ROBOT_LANE_X, 0, 0);
      r.group.rotation.y = Math.PI / 2;
      return;
    }
    r.carryId = carried.id;
    r.mode = s.mode === "home" ? "return" : s.mode;
    r.path = s.path.map(([x, y, z]) => new THREE.Vector3(x, y, z));
    r.pathIdx = Math.min(s.pathIdx, Math.max(0, r.path.length - 1));
    r.t = s.t;
    r.group.position.set(s.x, 0, s.z);
    r.group.rotation.y = s.rot;
    carried.box.position.copy(this.forkWorld());
  }

  private makeBox(): THREE.Group {
    const g = new THREE.Group();
    const card = this.std("#c9a06a", { roughness: 0.9 });
    g.add(this.mesh(this.box(0.5, 0.34, 0.4), card, 0, 0.17, 0));
    g.add(this.mesh(this.box(0.52, 0.03, 0.1), this.std("#e8dcc0"), 0, 0.35, 0));
    return g;
  }

  // ---- robot ----
  private sendRobotHome() {
    const r = this.robot;
    r.carryId = null;
    r.mode = "return";
    r.path = [new THREE.Vector3(ROBOT_LANE_X, 0, r.group.position.z), new THREE.Vector3(ROBOT_LANE_X, 0, 0)];
    r.pathIdx = 0;
    this.cmdDirty = true;
  }

  private moveRobot(dt: number): boolean {
    const r = this.robot;
    if (r.pathIdx >= r.path.length) return true;
    const target = r.path[r.pathIdx];
    const pos = r.group.position;
    const dx = target.x - pos.x;
    const dz = target.z - pos.z;
    const dist = Math.hypot(dx, dz);
    const speed = 2.2 * this.params.packSpeed;
    const step = Math.min(dist, dt * speed);
    if (dist > 1e-4) {
      pos.x += (dx / dist) * step;
      pos.z += (dz / dist) * step;
      r.group.rotation.y = Math.atan2(dx / dist, dz / dist);
    }
    if (dist - step < 0.04) {
      pos.x = target.x;
      pos.z = target.z;
      r.pathIdx++;
      return r.pathIdx >= r.path.length;
    }
    return false;
  }

  private forkWorld(): THREE.Vector3 {
    const r = this.robot.group;
    return new THREE.Vector3(r.position.x + Math.sin(r.rotation.y) * 0.55, 0.62, r.position.z + Math.cos(r.rotation.y) * 0.55);
  }

  private updateRobot(dt: number) {
    const r = this.robot;
    if (!this.active) return;
    if (r.mode === "home") {
      if (!r.carryId && !this.occupant("review")) {
        const next = [...this.jobs.values()]
          .filter((j) => j.queued && j.boxState === "shelf")
          .sort((a, b) => a.index - b.index)[0];
        if (next) {
          r.carryId = next.id;
          next.queued = false;
          r.mode = "toTable";
          r.path = [new THREE.Vector3(ROBOT_LANE_X, 0, this.grabZ()), new THREE.Vector3(TABLE_X, 0, this.grabZ())];
          r.pathIdx = 0;
          this.cmdDirty = true;
        }
      }
    } else if (r.mode === "toTable") {
      if (this.moveRobot(dt)) { r.mode = "grab"; r.t = 0; r.group.rotation.y = Math.PI; this.cmdDirty = true; }
    } else if (r.mode === "grab") {
      r.t += dt;
      const j = r.carryId ? this.jobs.get(r.carryId) : null;
      if (j && j.boxState === "shelf" && r.t > 0.12) {
        j.boxState = "carried";
        this.drawSigns();
        this.cmdDirty = true;
      }
      if (j && j.boxState === "carried") {
        const k = Math.min(1, Math.max(0, (r.t - 0.12) / 0.33));
        j.box.position.lerpVectors(this.shelfSlotPos(j.index), this.forkWorld(), k);
        // 提起再横移：斜穿桌面时从邻盒上方越过，不擦碰货架上的盒子。
        j.box.position.y += Math.sin(k * Math.PI) * 0.7;
      }
      if (r.t > 0.45) {
        r.mode = "toStart";
        r.path = [new THREE.Vector3(ROBOT_LANE_X, 0, this.grabZ()), new THREE.Vector3(ROBOT_LANE_X, 0, 0)];
        r.pathIdx = 0;
        this.cmdDirty = true;
      }
    } else if (r.mode === "toStart" || r.mode === "return") {
      const j = r.carryId ? this.jobs.get(r.carryId) : null;
      if (j && j.boxState === "carried") j.box.position.copy(this.forkWorld());
      if (this.moveRobot(dt)) {
        if (r.mode === "return") { r.mode = "home"; this.cmdDirty = true; }
        else { r.mode = "place"; r.t = 0; r.group.rotation.y = Math.PI / 2; this.cmdDirty = true; }
      }
    } else if (r.mode === "place") {
      r.t += dt;
      const j = r.carryId ? this.jobs.get(r.carryId) : null;
      if (j && j.boxState === "carried") {
        const k = Math.min(1, r.t / 0.45);
        j.box.position.lerpVectors(this.forkWorld(), new THREE.Vector3(REVIEW_PT.x, BELT_Y + 0.03, REVIEW_PT.z), k);
      }
      if (r.t > 0.45) {
        if (j && j.boxState === "carried") {
          j.boxState = "review";
          j.t = 0;
          j.box.position.set(REVIEW_PT.x, BELT_Y + 0.03, REVIEW_PT.z);
          this.drawLabel(this.stations.review, "review");
          this.cmdDirty = true;
        }
        r.carryId = null;
        r.mode = "home";
      }
    }
    r.tipMat.emissiveIntensity = 0.5 + Math.abs(Math.sin(this.clock.elapsedTime * 4)) * 0.6;
    r.eyeMat.emissiveIntensity = r.mode === "home" ? 0.5 : 1.0;
  }

  // ---- boxes ----
  private updateBoxes(dt: number) {
    if (!this.active) return;
    const speed = this.params.beltSpeed;
    const pack = this.params.packSpeed;
    for (const j of this.jobs.values()) {
      const m = j.box;
      if (j.boxState === "shelf") {
        m.position.copy(this.shelfSlotPos(j.index));
      } else if (j.boxState === "review") {
        j.t += dt * pack;
        m.position.set(REVIEW_PT.x, BELT_Y + 0.03, REVIEW_PT.z);
        if (j.t >= REVIEW_DUR) {
          j.boxState = "belt";
          j.s = this.sReview;
          this.drawLabel(this.stations.review, "review");
          this.cmdDirty = true;
        }
      } else if (j.boxState === "belt") {
        const step = dt * 1.6 * speed;
        let ns = j.s + step;
        // 与前车保持 0.7 间距：站点被占用时自然在站前排队，不叠盒。
        let limit = Infinity;
        for (const o of this.jobs.values()) {
          if (o === j) continue;
          let os = -1;
          if (o.boxState === "belt") os = o.s;
          else if (o.boxState === "inspect") os = this.sInspect;
          else if (o.boxState === "accept") os = this.sAccept;
          else if (o.boxState === "review") os = this.sReview;
          if (os > j.s + 1e-4) limit = Math.min(limit, os - 0.7);
        }
        ns = Math.min(ns, limit);
        if (j.s < this.sInspect && ns >= this.sInspect && !this.occupant("inspect")) {
          j.boxState = "inspect"; j.t = 0; j.s = this.sInspect;
          m.position.set(INSPECT_PT.x, BELT_Y + 0.03, INSPECT_PT.z);
          this.drawLabel(this.stations.inspect, "inspect"); this.drawMachineScreen(); this.cmdDirty = true;
          continue;
        }
        if (j.s < this.sAccept && ns >= this.sAccept && !this.occupant("accept")) {
          j.boxState = "accept"; j.t = 0; j.s = this.sAccept;
          m.position.set(ACCEPT_PT.x, BELT_Y + 0.03, ACCEPT_PT.z);
          this.drawLabel(this.stations.accept, "accept"); this.cmdDirty = true;
          continue;
        }
        j.s = ns;
        const pt = this.pointAt(j.s);
        m.position.set(pt.x, BELT_Y + 0.03, pt.z);
      } else if (j.boxState === "inspect") {
        j.t += dt * pack;
        m.position.set(INSPECT_PT.x, BELT_Y + 0.03, INSPECT_PT.z);
        if (j.t >= INSPECT_DUR) {
          j.boxState = "belt";
          j.s = this.sInspect;
          this.drawLabel(this.stations.inspect, "inspect");
          this.drawMachineScreen();
          this.cmdDirty = true;
        }
      } else if (j.boxState === "accept") {
        j.t += dt * pack;
        m.position.set(ACCEPT_PT.x, BELT_Y + 0.03, ACCEPT_PT.z);
        // 验收岗按住盒子等任务真正 done 才放行码垛，已验收数与 todo 状态始终一致。
        if (j.t >= ACCEPT_DUR && j.status === "done") {
          j.boxState = "drop";
          j.t = 0;
          j.pileSlot = this.pileCount++;
          j.dropFrom.copy(m.position);
          this.drawLabel(this.stations.accept, "accept");
          this.cmdDirty = true;
        }
      } else if (j.boxState === "lift") {
        j.t += dt;
        const k = Math.min(1, j.t / 0.5);
        m.position.lerpVectors(j.liftFrom, this.pileSlotPos(j.pileSlot), k);
        m.position.y += Math.sin(k * Math.PI) * (0.8 + 0.36 * Math.floor(j.pileSlot / 6));
        if (k >= 1) { j.boxState = "pile"; m.position.copy(this.pileSlotPos(j.pileSlot)); this.drawSigns(); this.cmdDirty = true; }
      } else if (j.boxState === "drop") {
        j.t += dt;
        const k = Math.min(1, j.t / 0.6);
        m.position.lerpVectors(j.dropFrom, this.pileSlotPos(j.pileSlot), k);
        // 抛物线越过已码垛的盒子，不低空穿过垛体。
        m.position.y += Math.sin(k * Math.PI) * (0.8 + 0.36 * Math.floor(j.pileSlot / 6));
        if (k >= 1) { j.boxState = "pile"; m.position.copy(this.pileSlotPos(j.pileSlot)); this.drawSigns(); this.cmdDirty = true; }
      }
    }
  }

  // ---- station & commander animation ----
  private updateActors(t: number) {
    const pack = this.params.packSpeed;
    const roles: { role: Role; state: BoxState; dur: number }[] = [
      { role: "review", state: "review", dur: REVIEW_DUR },
      { role: "inspect", state: "inspect", dur: INSPECT_DUR },
      { role: "accept", state: "accept", dur: ACCEPT_DUR },
    ];
    for (const { role, state, dur } of roles) {
      const a = this.stations[role];
      const j = this.occupant(state);
      const busy = !!j && this.active;
      const ph = t * pack + a.phase;
      if (busy) {
        const k = Math.min(1, j!.t / dur);
        const bob = Math.sin(ph * 9) * 0.05;
        a.body.position.y = 0.7 + bob;
        a.head.position.y = 1.1 + bob;
        a.head.rotation.x = 0.18 + Math.sin(ph * 9) * 0.06;
        if (role === "review") {
          // 盖章：手臂周期性抬起落下。
          a.armR.rotation.x = -0.9 - Math.abs(Math.sin(ph * 6)) * 0.7;
          a.armL.rotation.x = -0.3;
        } else if (role === "inspect") {
          a.armL.rotation.x = Math.sin(ph * 12) * 0.5 - 0.5;
          a.armR.rotation.x = Math.cos(ph * 12) * 0.5 - 0.5;
        } else {
          a.armR.rotation.x = -0.6 + Math.sin(ph * 7) * 0.35;
          a.armL.rotation.x = -0.2;
          a.head.rotation.x = 0.25 + Math.sin(ph * 5) * 0.1;
        }
        a.collarMat.emissiveIntensity = 0.4;
        if (a.zz) a.zz.visible = false;
      } else {
        const breathe = Math.sin(t * 1.4 + a.phase) * 0.02;
        a.body.position.y = 0.66 + breathe;
        a.head.position.y = 1.06 + breathe;
        a.head.rotation.x = 0.12;
        a.armL.rotation.x = 0;
        a.armR.rotation.x = 0;
        a.collarMat.emissiveIntensity = 0.15;
        const idleAll = this.active && ![...this.jobs.values()].some((x) => x.boxState !== "shelf" && x.boxState !== "pile");
        if (a.zz) {
          a.zz.visible = !this.active || idleAll;
          if (a.zz.visible) {
            a.zz.position.y = 1.5 + ((t * 0.5 + a.phase) % 1) * 0.4;
            (a.zz.material as THREE.SpriteMaterial).opacity = 1 - ((t * 0.5 + a.phase) % 1);
          }
        }
      }
    }
    // 检测机：活塞与扫描头只在检测时动作。
    const inspecting = !!this.occupant("inspect") && this.active;
    const iph = t * pack;
    this.piston.position.y = inspecting ? 1.3 - Math.abs(Math.sin(iph * 8)) * 0.35 : 1.3;
    this.scanHead.position.y = inspecting ? 1.18 - Math.abs(Math.sin(iph * 8)) * 0.1 : 1.18;
    this.scanMat.emissiveIntensity = inspecting ? 0.6 + Math.abs(Math.sin(iph * 10)) * 0.5 : 0.25;
    // 指挥员：伏案微动，偶尔抬头看大屏。
    this.commanders.forEach((a, i) => {
      const ph = t * 1.6 + a.phase + i;
      a.armL.rotation.x = -0.5 + Math.sin(ph * 5) * 0.18;
      a.armR.rotation.x = -0.5 + Math.cos(ph * 5.7) * 0.18;
      a.head.rotation.x = 0.1 + Math.max(0, Math.sin(t * 0.4 + i * 2.1)) * 0.25;
      a.body.position.y = 0.56 + Math.sin(t * 1.3 + a.phase) * 0.015;
      a.collarMat.emissiveIntensity = 0.2 + Math.max(0, Math.sin(t * 0.9 + i)) * 0.15;
    });
  }

  // ---- camera (fixed) ----
  private fitCamera() {
    const left = WALL_LEFT_X + 0.4;
    const right = ROOM_RIGHT_X - 0.4;
    const zmin = DECK_BACK_Z - 0.5;
    const zmax = PILE_Z + 1.3;
    const center = new THREE.Vector3((left + right) / 2, 1.1, (zmin + zmax) / 2);
    const tanV = Math.tan(THREE.MathUtils.degToRad(this.camera.fov / 2));
    const tanH = tanV * Math.max(0.4, this.camera.aspect);
    // 浅机位（约 33° 俯角）：固定岗位、机器人纵巷与指挥中心同屏，画面贴满画布。
    const dir = new THREE.Vector3(0.42, 0.55, 0.72).normalize();
    const worldUp = new THREE.Vector3(0, 1, 0);
    const rightV = new THREE.Vector3().crossVectors(dir, worldUp);
    if (rightV.lengthSq() < 1e-6) rightV.set(1, 0, 0);
    rightV.normalize();
    const upV = new THREE.Vector3().crossVectors(rightV, dir).normalize();
    const pts: THREE.Vector3[] = [];
    const push = (x: number, y: number, z: number) => pts.push(new THREE.Vector3(x, y, z).sub(center));
    const deckW = SHELF_COLS * 0.6 + 0.4;
    const deckD = this.tableRows * 0.6 + 0.4;
    const cz = DECK_BACK_Z + deckD / 2;
    for (const dx of [-deckW / 2, deckW / 2]) for (const dz of [-deckD / 2, deckD / 2]) push(TABLE_X + dx, 0.9, cz + dz);
    push(TABLE_X, 3.15, BACK_WALL_Z + 0.3);
    for (const pt of this.pathPts) { push(pt.x - 0.6, 0, pt.z - 0.6); push(pt.x + 0.6, 0, pt.z + 0.6); push(pt.x, 0.75, pt.z); }
    push(-1.9, 2.0, -1.1);
    push(0.5, 1.0, -1.4);
    push(INSPECT_PT.x - 0.85, 0, ROW_GAP + 1.05 - 0.6);
    push(INSPECT_PT.x + 0.85, 2.25, ROW_GAP + 1.05 + 0.6);
    push(INSPECT_PT.x + 1.0, 2.0, 2.85);
    push(3.7 + 1.0, 2.0, 6.65);
    push(2.7 - 0.5, 1.0, 6.5);
    for (const gz of [this.grabZ(), 0]) push(ROBOT_LANE_X, 1.1, gz);
    push(TABLE_X, 1.1, this.grabZ());
    for (let s = 0; s < 6; s++) { const pp = this.pileSlotPos(s); push(pp.x - 0.35, 0.6, pp.z - 0.3); push(pp.x + 0.35, 0.6, pp.z + 0.3); }
    for (const dx of [-0.85, 0.85]) for (const dz of [-1.05, 1.05]) push(PILE_X + 0.31 + dx, 0.1, PILE_Z + dz);
    push(PILE_X + 0.31, 1.2, PILE_Z + 1.5);
    // 指挥中心大屏与三席指挥台。
    const cosR = Math.cos(CMD_ROT);
    const sinR = Math.sin(CMD_ROT);
    for (const lx of [-1.85, 1.85]) {
      for (const [ly, lz] of [[0.9, 0], [3.15, 0]] as [number, number][]) {
        push(CMD_X + lx * cosR + lz * sinR, ly, CMD_Z - lx * sinR + lz * cosR);
      }
    }
    for (const lx of CMD_SEAT_LXS) {
      const sx = CMD_X + lx * cosR + CMD_SEAT_LZ * sinR;
      const sz = CMD_Z - lx * sinR + CMD_SEAT_LZ * cosR;
      push(sx - 0.6, 0, sz - 0.5);
      push(sx + 0.6, 1.3, sz + 0.5);
    }
    let d = 14;
    for (let it = 0; it < 5; it++) {
      let mm = 0;
      for (const c of pts) {
        const depth = Math.max(0.5, d - c.dot(dir));
        mm = Math.max(mm, Math.abs(c.dot(rightV)) / (depth * tanH), Math.abs(c.dot(upV)) / (depth * tanV));
      }
      d *= mm;
    }
    this.camera.position.copy(center.clone().add(dir.clone().multiplyScalar(d)));
    this.camera.lookAt(center);
  }

  private loop = () => {
    if (this.disposed) return;
    this.raf = requestAnimationFrame(this.loop);
    const dt = Math.min(0.05, this.clock.getDelta());
    const t = this.clock.elapsedTime;
    const bs = this.active ? dt * 0.5 * this.params.beltSpeed : 0;
    for (const b of this.beltTexs) {
      // 顶面 UV：u 随 +x 增大、v 随 +z 减小，所以横段减 offset.x、竖段加 offset.y 才是前进方向。
      if (b.horiz) b.tex.offset.x -= bs * b.sign;
      else b.tex.offset.y += bs * b.sign;
    }
    this.updateRobot(dt);
    this.updateBoxes(dt);
    this.updateActors(t);
    this.cmdTimer += dt;
    if (this.cmdDirty || (this.active && this.cmdTimer > 0.25)) {
      this.cmdTimer = 0;
      this.drawCommand();
    }
    this.renderer.render(this.scene, this.camera);
  };

  private resize() {
    const w = Math.max(1, this.container.clientWidth);
    const h = Math.max(1, this.container.clientHeight);
    this.renderer.setSize(w, h, false);
    this.camera.aspect = w / h;
    this.camera.updateProjectionMatrix();
    this.fitCamera();
  }

  dispose() {
    // 卸载（切会话、收起面板）之前把这会儿的进度留下，下次重建照原样接着画。
    this.saveSnapshot();
    this.disposed = true;
    cancelAnimationFrame(this.raf);
    this.ro.disconnect();
    for (const role of ["review", "inspect", "accept"] as Role[]) {
      const a = this.stations[role];
      if (a && a.labelTex) a.labelTex.dispose();
    }
    if (this.machineScreenTex) this.machineScreenTex.dispose();
    if (this.tableTex) this.tableTex.dispose();
    if (this.acceptSignTex) this.acceptSignTex.dispose();
    if (this.cmdTex) this.cmdTex.dispose();
    this.shadowTex.dispose();
    if (this.beltTexH) this.beltTexH.dispose();
    if (this.beltTexV) this.beltTexV.dispose();
    for (const b of this.beltTexs) b.tex.dispose();
    for (const g of this.geom.values()) g.dispose();
    for (const m of this.mats) m.dispose();
    this.scene.traverse((o) => {
      const me = o as THREE.Mesh;
      if (me.geometry) me.geometry.dispose();
    });
    this.renderer.dispose();
    if (this.renderer.domElement.parentElement === this.container) this.container.removeChild(this.renderer.domElement);
  }
}