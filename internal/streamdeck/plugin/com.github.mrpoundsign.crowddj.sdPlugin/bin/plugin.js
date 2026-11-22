#!/usr/bin/env node
"use strict";

const http = require("http");
const crypto = require("crypto");
const EventEmitter = require("events");

// --- Lightweight pure-Node RFC 6455 WebSocket Client (fallback if global WebSocket unavailable) ---
class SimpleWebSocket extends EventEmitter {
  constructor(urlStr) {
    super();
    this.url = new URL(urlStr);
    this.socket = null;
    this.readyState = 0; // 0: CONNECTING, 1: OPEN, 2: CLOSING, 3: CLOSED
    this._buffer = Buffer.alloc(0);
    this._connect();
  }

  _connect() {
    const key = crypto.randomBytes(16).toString("base64");
    const path = (this.url.pathname || "/") + (this.url.search || "");
    const req = http.request({
      hostname: this.url.hostname,
      port: this.url.port || (this.url.protocol === "https:" ? 443 : 80),
      path: path,
      method: "GET",
      headers: {
        "Connection": "Upgrade",
        "Upgrade": "websocket",
        "Sec-WebSocket-Key": key,
        "Sec-WebSocket-Version": "13",
        "Host": `${this.url.hostname}:${this.url.port || 80}`
      }
    });

    req.on("upgrade", (res, socket, head) => {
      this.socket = socket;
      this.readyState = 1;
      socket.on("data", (chunk) => this._processData(chunk));
      socket.on("close", () => {
        this.readyState = 3;
        if (typeof this.onclose === "function") this.onclose({ type: "close" });
        this.emit("close");
      });
      socket.on("error", (err) => {
        if (typeof this.onerror === "function") this.onerror(err);
        if (this.listenerCount("error") > 0) this.emit("error", err);
      });

      if (typeof this.onopen === "function") this.onopen({ type: "open" });
      this.emit("open");
      if (head && head.length > 0) {
        this._processData(head);
      }
    });

    req.on("response", (res) => {
      res.resume();
      this.readyState = 3;
      const err = new Error(`WebSocket upgrade failed with HTTP ${res.statusCode}`);
      if (typeof this.onerror === "function") this.onerror(err);
      if (this.listenerCount("error") > 0) this.emit("error", err);
      if (typeof this.onclose === "function") this.onclose({ type: "close" });
      this.emit("close");
    });

    req.on("error", (err) => {
      this.readyState = 3;
      if (typeof this.onerror === "function") this.onerror(err);
      if (this.listenerCount("error") > 0) this.emit("error", err);
      if (typeof this.onclose === "function") this.onclose({ type: "close" });
      this.emit("close");
    });

    req.end();
  }

  _processData(chunk) {
    this._buffer = Buffer.concat([this._buffer, chunk]);
    while (this._buffer.length >= 2) {
      const firstByte = this._buffer[0];
      const secondByte = this._buffer[1];
      const opcode = firstByte & 0x0f;
      const masked = (secondByte & 0x80) !== 0;
      let payloadLen = secondByte & 0x7f;
      let offset = 2;

      if (payloadLen === 126) {
        if (this._buffer.length < 4) return;
        payloadLen = this._buffer.readUInt16BE(2);
        offset = 4;
      } else if (payloadLen === 127) {
        if (this._buffer.length < 10) return;
        const high = this._buffer.readUInt32BE(2);
        const low = this._buffer.readUInt32BE(6);
        payloadLen = (high * 0x100000000) + low;
        offset = 10;
      }

      let maskKey = null;
      if (masked) {
        if (this._buffer.length < offset + 4) return;
        maskKey = this._buffer.subarray(offset, offset + 4);
        offset += 4;
      }

      if (this._buffer.length < offset + payloadLen) return;

      let payload = this._buffer.subarray(offset, offset + payloadLen);
      this._buffer = this._buffer.subarray(offset + payloadLen);

      if (masked && maskKey) {
        const unmasked = Buffer.alloc(payloadLen);
        for (let i = 0; i < payloadLen; i++) {
          unmasked[i] = payload[i] ^ maskKey[i % 4];
        }
        payload = unmasked;
      }

      if (opcode === 0x01) { // Text
        const str = payload.toString("utf8");
        const evt = { data: str };
        if (typeof this.onmessage === "function") this.onmessage(evt);
        this.emit("message", evt);
      } else if (opcode === 0x08) { // Close
        this.close();
      } else if (opcode === 0x09) { // Ping
        this._sendFrame(0x0a, payload);
      }
    }
  }

  _sendFrame(opcode, dataBuf) {
    if (!this.socket || this.readyState !== 1) return;
    const len = dataBuf.length;
    const mask = crypto.randomBytes(4);
    let header;
    if (len <= 125) {
      header = Buffer.alloc(2);
      header[0] = 0x80 | (opcode & 0x0f);
      header[1] = 0x80 | len;
    } else if (len <= 65535) {
      header = Buffer.alloc(4);
      header[0] = 0x80 | (opcode & 0x0f);
      header[1] = 0x80 | 126;
      header.writeUInt16BE(len, 2);
    } else {
      header = Buffer.alloc(10);
      header[0] = 0x80 | (opcode & 0x0f);
      header[1] = 0x80 | 127;
      header.writeBigUInt64BE(BigInt(len), 2);
    }

    const maskedData = Buffer.alloc(len);
    for (let i = 0; i < len; i++) {
      maskedData[i] = dataBuf[i] ^ mask[i % 4];
    }

    this.socket.write(Buffer.concat([header, mask, maskedData]));
  }

  send(data) {
    const buf = Buffer.isBuffer(data) ? data : Buffer.from(String(data), "utf8");
    this._sendFrame(0x01, buf);
  }

  close() {
    if (this.readyState === 1 && this.socket) {
      this._sendFrame(0x08, Buffer.alloc(0));
      this.readyState = 2;
      this.socket.end();
    }
    this.readyState = 3;
  }
}

function createWebSocket(urlStr) {
  if (typeof globalThis.WebSocket !== "undefined") {
    try {
      return new globalThis.WebSocket(urlStr);
    } catch {}
  }
  return new SimpleWebSocket(urlStr);
}

// --- XML Escaping & SVG Generation Helpers ---
function escapeXml(str) {
  if (!str) return "";
  return String(str)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&apos;");
}

function truncateString(str, maxLen) {
  if (!str) return "";
  const s = String(str).trim();
  if (s.length <= maxLen) return s;
  return s.substring(0, maxLen - 1) + "…";
}

// Action UUIDs
const ACTION_PLAYPAUSE = "com.github.mrpoundsign.crowddj.playpause";
const ACTION_SKIP      = "com.github.mrpoundsign.crowddj.skip";
const ACTION_REQUESTS  = "com.github.mrpoundsign.crowddj.requests";
const ACTION_VOLUME    = "com.github.mrpoundsign.crowddj.volume";

class CrowdDJPlugin {
  constructor() {
    this.sdPort = 0;
    this.pluginUUID = "";
    this.registerEvent = "";
    this.sdWs = null;

    this.globalSettings = {
      host: "127.0.0.1",
      port: 8766,
      token: "",
      crowddjUrl: ""
    };

    this.actions = new Map(); // context -> { action, context, settings }
    this.state = {
      playbackState: "idle", // "playing", "paused", "idle"
      isPlaying: false,
      isPaused: false,
      currentTrackTitle: "",
      queueCount: 0,
      acceptingRequests: true,
      volume: 0.8,
      muted: false
    };

    this.crowdDjWs = null;
    this.connected = false;
    this.reconnectTimer = null;
    this.shuttingDown = false;
  }

  startFromArgs(argv) {
    for (let i = 0; i < argv.length; i++) {
      const arg = argv[i];
      if (arg === "-port" && i + 1 < argv.length) {
        this.sdPort = parseInt(argv[++i], 10);
      } else if (arg === "-pluginUUID" && i + 1 < argv.length) {
        this.pluginUUID = argv[++i];
      } else if (arg === "-registerEvent" && i + 1 < argv.length) {
        this.registerEvent = argv[++i];
      } else if ((arg === "-serverUrl" || arg === "-crowddjUrl") && i + 1 < argv.length) {
        this.globalSettings.crowddjUrl = argv[++i];
      }
    }

    if (!this.sdPort || !this.pluginUUID || !this.registerEvent) {
      throw new Error("Missing required Stream Deck CLI arguments (-port, -pluginUUID, -registerEvent)");
    }

    this.connectStreamDeck();
    this.connectCrowdDJ();
  }

  connectStreamDeck() {
    const url = `ws://127.0.0.1:${this.sdPort}`;
    this.sdWs = createWebSocket(url);

    this.sdWs.onopen = () => {
      this.sendToSD({
        event: this.registerEvent,
        uuid: this.pluginUUID
      });
      this.sendToSD({
        event: "getGlobalSettings",
        context: this.pluginUUID
      });
    };

    this.sdWs.onmessage = (evt) => {
      try {
        const msg = JSON.parse(String(evt.data));
        this.handleStreamDeckMessage(msg);
      } catch {}
    };

    this.sdWs.onclose = () => {
      if (!this.shuttingDown) {
        process.exit(0);
      }
    };
  }

  sendToSD(msg) {
    if (this.sdWs && (this.sdWs.readyState === 1 || this.sdWs.readyState === "OPEN")) {
      this.sdWs.send(JSON.stringify(msg));
    }
  }

  buildCrowdDJUrl() {
    if (this.globalSettings.crowddjUrl) {
      return this.globalSettings.crowddjUrl;
    }
    const host = this.globalSettings.host || "127.0.0.1";
    const port = this.globalSettings.port || 8766;
    const token = this.globalSettings.token || "";
    const tokenParam = token ? `?token=${encodeURIComponent(token)}` : "";
    return `ws://${host}:${port}/ws${tokenParam}`;
  }

  connectCrowdDJ() {
    if (this.shuttingDown) return;
    const wasConnected = this.connected;
    this.connected = false;
    if (this.crowdDjWs) {
      const prev = this.crowdDjWs;
      this.crowdDjWs = null;
      prev.onopen = null;
      prev.onmessage = null;
      prev.onerror = null;
      prev.onclose = null;
      try {
        prev.close();
      } catch {}
    }
    if (wasConnected) {
      this.refreshAllActions();
    }

    const url = this.buildCrowdDJUrl();
    try {
      const ws = createWebSocket(url);
      this.crowdDjWs = ws;

      ws.onopen = () => {
        if (this.crowdDjWs !== ws) return;
        this.connected = true;
        this.refreshAllActions();
        // Request current state immediately on connect
        try {
          ws.send(JSON.stringify({ action: "get_state" }));
        } catch {}
      };

      ws.onmessage = (evt) => {
        if (this.crowdDjWs !== ws) return;
        try {
          const raw = JSON.parse(String(evt.data));
          this.updateState(raw);
        } catch {}
      };

      ws.onclose = () => {
        if (this.crowdDjWs === ws) {
          this.crowdDjWs = null;
          if (this.connected) {
            this.connected = false;
            this.refreshAllActions();
          }
        }
        if (!this.shuttingDown && this.crowdDjWs === null) {
          this.scheduleReconnect();
        }
      };

      ws.onerror = () => {
        // close event will trigger reconnect
      };
    } catch {
      this.scheduleReconnect();
    }
  }

  scheduleReconnect() {
    if (this.reconnectTimer || this.shuttingDown) return;
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.connectCrowdDJ();
    }, 2000);
  }

  updateState(raw) {
    if (!raw || typeof raw !== "object") return;
    if (raw.type && raw.type !== "state") return;
    const s = raw.state || raw.payload || raw;
    if (!s || typeof s !== "object") return;

    // Playback state
    if (s.playback_state === "playing" || s.status === "playing" || (s.playing === true && !s.paused) || (s.is_playing === true && !s.paused)) {
      this.state.playbackState = "playing";
      this.state.isPlaying = true;
      this.state.isPaused = false;
    } else if (s.playback_state === "paused" || s.status === "paused" || s.paused === true) {
      this.state.playbackState = "paused";
      this.state.isPlaying = false;
      this.state.isPaused = true;
    } else {
      this.state.playbackState = "idle";
      this.state.isPlaying = false;
      this.state.isPaused = false;
    }

    // Current track title
    if (s.current_track && typeof s.current_track === "object") {
      this.state.currentTrackTitle = s.current_track.title || s.current_track.name || "";
    } else if (typeof s.current_track === "string") {
      this.state.currentTrackTitle = s.current_track;
    } else if (s.title) {
      this.state.currentTrackTitle = s.title;
    } else {
      this.state.currentTrackTitle = "";
    }

    // Queue count
    if (typeof s.queue_length === "number") {
      this.state.queueCount = s.queue_length;
    } else if (typeof s.queue_count === "number") {
      this.state.queueCount = s.queue_count;
    } else if (typeof s.total_request_count === "number") {
      this.state.queueCount = s.total_request_count;
    } else if (typeof s.queue_depth === "number") {
      this.state.queueCount = s.queue_depth;
    } else if (Array.isArray(s.request_queue)) {
      this.state.queueCount = s.request_queue.length;
    } else if (Array.isArray(s.queue)) {
      this.state.queueCount = s.queue.length;
    }

    // Song requests open/closed
    if (typeof s.accepting_requests === "boolean") {
      this.state.acceptingRequests = s.accepting_requests;
    } else if (typeof s.requests_enabled === "boolean") {
      this.state.acceptingRequests = s.requests_enabled;
    } else if (typeof s.requests_open === "boolean") {
      this.state.acceptingRequests = s.requests_open;
    }

    // Volume & Mute
    if (typeof s.volume === "number") {
      this.state.volume = s.volume > 1.0 ? s.volume / 100.0 : s.volume;
    }
    if (typeof s.muted === "boolean") {
      this.state.muted = s.muted;
    }

    this.refreshAllActions();
  }

  sendAction(actionPayload, actionContext) {
    const jsonStr = JSON.stringify(actionPayload);

    if (this.crowdDjWs && (this.crowdDjWs.readyState === 1 || this.crowdDjWs.readyState === "OPEN")) {
      try {
        this.crowdDjWs.send(jsonStr);
        return;
      } catch {}
    }

    // Fallback: POST to HTTP endpoint /api/control only when WS is disconnected or send failed
    let host = this.globalSettings.host || "127.0.0.1";
    let port = this.globalSettings.port || 8766;
    let token = this.globalSettings.token || "";
    if (this.globalSettings.crowddjUrl) {
      try {
        const u = new URL(this.globalSettings.crowddjUrl);
        if (u.hostname) host = u.hostname;
        if (u.port) port = Number(u.port);
        if (!token) {
          token = u.searchParams.get("token") || u.searchParams.get("auth_token") || "";
        }
      } catch {}
    }
    const req = http.request({
      hostname: host,
      port: port,
      path: "/api/control",
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        "Content-Length": Buffer.byteLength(jsonStr),
        ...(token ? { "Authorization": `Bearer ${token}` } : {})
      },
      timeout: 2000
    }, (res) => {
      let body = "";
      res.on("data", chunk => body += chunk);
      res.on("end", () => {
        if (res.statusCode && res.statusCode >= 400) {
          if (actionContext) {
            this.sendToSD({ event: "showAlert", context: actionContext });
          }
          return;
        }
        try {
          if (body.trim().startsWith("{")) {
            const parsed = JSON.parse(body);
            this.connected = true;
            this.updateState(parsed);
          }
        } catch {}
      });
    });

    req.on("timeout", () => {
      req.destroy(new Error("timeout"));
    });

    req.on("error", () => {
      if (actionContext) {
        this.sendToSD({ event: "showAlert", context: actionContext });
      }
    });

    req.write(jsonStr);
    req.end();
  }

  handleStreamDeckMessage(msg) {
    switch (msg.event) {
      case "didReceiveGlobalSettings": {
        const s = msg.payload?.settings ?? {};
        const prevUrl = this.buildCrowdDJUrl();
        this.globalSettings = { ...this.globalSettings, ...s };
        if (this.buildCrowdDJUrl() !== prevUrl) {
          this.connectCrowdDJ();
        }
        break;
      }

      case "willAppear": {
        if (msg.context && msg.action) {
          this.actions.set(msg.context, {
            action: msg.action,
            context: msg.context,
            settings: msg.payload?.settings ?? {}
          });
          this.refreshAction(this.actions.get(msg.context));
        }
        break;
      }

      case "willDisappear": {
        if (msg.context) {
          this.actions.delete(msg.context);
        }
        break;
      }

      case "didReceiveSettings": {
        if (msg.context && this.actions.has(msg.context)) {
          const inst = this.actions.get(msg.context);
          inst.settings = msg.payload?.settings ?? {};
          this.refreshAction(inst);
        }
        break;
      }

      case "keyDown": {
        if (msg.context && msg.action) {
          const inst = this.actions.get(msg.context) ?? {
            action: msg.action,
            context: msg.context,
            settings: msg.payload?.settings ?? {}
          };
          this.handleKeyDown(inst);
        }
        break;
      }

      case "dialRotate": {
        if (msg.context && msg.action) {
          const inst = this.actions.get(msg.context) ?? {
            action: msg.action,
            context: msg.context,
            settings: msg.payload?.settings ?? {}
          };
          const ticks = typeof msg.payload?.ticks === "number" ? msg.payload.ticks : 0;
          this.handleDialRotate(inst, ticks);
        }
        break;
      }

      case "dialDown":
      case "dialPress":
      case "touchTap": {
        if (msg.payload?.pressed === false) {
          break;
        }
        if (msg.context && msg.action) {
          const inst = this.actions.get(msg.context) ?? {
            action: msg.action,
            context: msg.context,
            settings: msg.payload?.settings ?? {}
          };
          this.handleDialPress(inst);
        }
        break;
      }
    }
  }

  handleKeyDown(inst) {
    switch (inst.action) {
      case ACTION_PLAYPAUSE: {
        const behavior = inst.settings.keyBehavior || "toggle";
        if (behavior === "play") {
          this.sendAction({ action: "play" }, inst.context);
        } else if (behavior === "pause") {
          this.sendAction({ action: "pause" }, inst.context);
        } else {
          this.sendAction({ action: "toggle_play" }, inst.context);
        }
        break;
      }

      case ACTION_SKIP: {
        this.sendAction({ action: "skip" }, inst.context);
        break;
      }

      case ACTION_REQUESTS: {
        const behavior = inst.settings.keyBehavior || "toggle";
        if (behavior === "open") {
          this.sendAction({ action: "open_requests" }, inst.context);
        } else if (behavior === "close") {
          this.sendAction({ action: "close_requests" }, inst.context);
        } else {
          this.sendAction({ action: "toggle_requests" }, inst.context);
        }
        break;
      }

      case ACTION_VOLUME: {
        const act = inst.settings.keypadAction || "mute_toggle";
        if (act === "step_up") {
          const step = Number(inst.settings.step ?? 5);
          const delta = (Number.isFinite(step) && step > 0 ? step : 5) / 100.0;
          this.sendAction({ action: "volume", delta: delta }, inst.context);
        } else if (act === "step_down") {
          const step = Number(inst.settings.step ?? 5);
          const delta = -(Number.isFinite(step) && step > 0 ? step : 5) / 100.0;
          this.sendAction({ action: "volume", delta: delta }, inst.context);
        } else {
          this.sendAction({ action: "volume", mute_toggle: true }, inst.context);
        }
        break;
      }
    }
  }

  handleDialRotate(inst, ticks) {
    if (inst.action === ACTION_VOLUME && ticks !== 0) {
      const step = Number(inst.settings.step ?? 5);
      const stepRatio = (Number.isFinite(step) && step > 0 ? step : 5) / 100.0;
      const delta = ticks * stepRatio;
      this.sendAction({ action: "volume", delta: delta }, inst.context);
    }
  }

  handleDialPress(inst) {
    if (inst.action === ACTION_VOLUME) {
      this.sendAction({ action: "volume", mute_toggle: true }, inst.context);
    }
  }

  refreshAllActions() {
    for (const inst of this.actions.values()) {
      this.refreshAction(inst);
    }
  }

  clearNativeTitle(context) {
    this.sendToSD({
      event: "setTitle",
      context,
      payload: { title: "", target: 0 }
    });
  }

  sendSvgImage(context, bg, border, innerSvg) {
    const svg = `
      <svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">
        <rect x="4" y="4" width="136" height="136" rx="22" fill="${bg}" stroke="${border}" stroke-width="4" />
        ${innerSvg}
      </svg>
    `.trim();
    const image = `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`;
    this.sendToSD({
      event: "setImage",
      context,
      payload: { image, target: 0 }
    });
  }

  renderOfflineAction(inst) {
    const bg = "#18181B";
    const border = "#3F3F46";
    const icon = "#52525B";
    const label = "#71717A";
    const status = "#52525B";

    switch (inst.action) {
      case ACTION_PLAYPAUSE:
        this.sendSvgImage(inst.context, bg, border, `
          <polygon points="58,34 96,54 58,74" fill="${icon}" />
          <text x="72" y="100" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="${label}" text-anchor="middle">PLAY / PAUSE</text>
          <text x="72" y="122" font-family="Segoe UI, Arial, sans-serif" font-size="13" font-weight="700" fill="${status}" text-anchor="middle">OFFLINE</text>
        `);
        break;

      case ACTION_SKIP:
        this.sendSvgImage(inst.context, bg, border, `
          <polygon points="44,38 68,54 44,70" fill="${icon}" />
          <polygon points="68,38 92,54 68,70" fill="${icon}" />
          <rect x="94" y="38" width="6" height="32" rx="2" fill="${icon}" />
          <text x="72" y="98" font-family="Segoe UI, Arial, sans-serif" font-size="16" font-weight="700" fill="${label}" text-anchor="middle">SKIP</text>
          <text x="72" y="122" font-family="Segoe UI, Arial, sans-serif" font-size="13" font-weight="700" fill="${status}" text-anchor="middle">OFFLINE</text>
        `);
        break;

      case ACTION_REQUESTS:
        this.sendSvgImage(inst.context, bg, border, `
          <circle cx="72" cy="48" r="20" stroke="${icon}" stroke-width="4" fill="none" />
          <line x1="62" y1="48" x2="82" y2="48" stroke="${icon}" stroke-width="4" stroke-linecap="round" />
          <text x="72" y="98" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="${label}" text-anchor="middle">REQUESTS</text>
          <text x="72" y="122" font-family="Segoe UI, Arial, sans-serif" font-size="13" font-weight="700" fill="${status}" text-anchor="middle">OFFLINE</text>
        `);
        break;

      case ACTION_VOLUME:
        this.sendSvgImage(inst.context, bg, border, `
          <path d="M46 42 L56 42 L68 32 L68 64 L56 54 L46 54 Z" fill="${icon}" />
          <path d="M76 38 C82 44 82 52 76 58" stroke="${icon}" stroke-width="4" fill="none" stroke-linecap="round" />
          <path d="M83 31 C93 42 93 54 83 65" stroke="${icon}" stroke-width="4" fill="none" stroke-linecap="round" />
          <text x="72" y="94" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="${label}" text-anchor="middle">VOLUME</text>
          <text x="72" y="114" font-family="Segoe UI, Arial, sans-serif" font-size="13" font-weight="700" fill="${status}" text-anchor="middle">OFFLINE</text>
          <rect x="22" y="124" width="100" height="6" rx="3" fill="#27272A" />
        `);
        this.sendToSD({
          event: "setFeedback",
          context: inst.context,
          payload: {
            title: "Master Volume",
            value: "OFFLINE",
            indicator: { value: 0 }
          }
        });
        break;
    }
  }

  refreshAction(inst) {
    if (!inst) return;
    this.clearNativeTitle(inst.context);
    if (!this.connected) {
      this.renderOfflineAction(inst);
      return;
    }
    const s = this.state;

    switch (inst.action) {
      case ACTION_PLAYPAUSE: {
        let accent = "#64748B"; // slate for idle
        let border = "#475569";
        let statusText = "IDLE";
        let iconSvg = `<polygon points="58,34 96,54 58,74" fill="${accent}" />`;

        if (s.playbackState === "playing") {
          accent = "#22C55E"; // emerald green
          border = "#22C55E";
          statusText = "PLAYING";
          iconSvg = `
            <rect x="52" y="34" width="14" height="40" rx="4" fill="${accent}" />
            <rect x="78" y="34" width="14" height="40" rx="4" fill="${accent}" />
          `;
        } else if (s.playbackState === "paused") {
          accent = "#F59E0B"; // amber
          border = "#F59E0B";
          statusText = "PAUSED";
          iconSvg = `<polygon points="58,34 96,54 58,74" fill="${accent}" />`;
        }

        const titleText = s.currentTrackTitle ? truncateString(s.currentTrackTitle, 14) : "No Track";
        const svg = `
          <svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">
            <rect x="4" y="4" width="136" height="136" rx="22" fill="#0F172A" stroke="${border}" stroke-width="4" />
            ${iconSvg}
            <text x="72" y="100" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="#F8FAFC" text-anchor="middle">${escapeXml(titleText)}</text>
            <text x="72" y="122" font-family="Segoe UI, Arial, sans-serif" font-size="13" font-weight="700" fill="${accent}" text-anchor="middle">${statusText}</text>
          </svg>
        `.trim();

        const image = `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`;
        this.sendToSD({
          event: "setImage",
          context: inst.context,
          payload: { image, target: 0 }
        });
        break;
      }

      case ACTION_SKIP: {
        const accent = "#06B6D4";
        const qCount = typeof s.queueCount === "number" ? s.queueCount : 0;
        const svg = `
          <svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">
            <rect x="4" y="4" width="136" height="136" rx="22" fill="#0F172A" stroke="${accent}" stroke-width="4" />
            <polygon points="44,38 68,54 44,70" fill="${accent}" />
            <polygon points="68,38 92,54 68,70" fill="${accent}" />
            <rect x="94" y="38" width="6" height="32" rx="2" fill="${accent}" />
            <text x="72" y="98" font-family="Segoe UI, Arial, sans-serif" font-size="16" font-weight="700" fill="#F8FAFC" text-anchor="middle">SKIP</text>
            <text x="72" y="122" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="#38BDF8" text-anchor="middle">Queue: ${qCount}</text>
          </svg>
        `.trim();

        const image = `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`;
        this.sendToSD({
          event: "setImage",
          context: inst.context,
          payload: { image, target: 0 }
        });
        break;
      }

      case ACTION_REQUESTS: {
        const open = s.acceptingRequests !== false;
        const accent = open ? "#10B981" : "#F43F5E";
        const bg = open ? "#064E3B" : "#4C0519";
        const status = open ? "OPEN" : "CLOSED";
        const statusColor = open ? "#34D399" : "#FB7185";

        let iconSvg;
        if (open) {
          iconSvg = `
            <circle cx="72" cy="48" r="20" stroke="${accent}" stroke-width="4" fill="none" />
            <path d="M62 48 L68 54 L82 40" stroke="#34D399" stroke-width="4" stroke-linecap="round" stroke-linejoin="round" fill="none" />
          `;
        } else {
          iconSvg = `
            <circle cx="72" cy="48" r="20" stroke="${accent}" stroke-width="4" fill="none" />
            <line x1="62" y1="38" x2="82" y2="58" stroke="#FB7185" stroke-width="4" stroke-linecap="round" />
            <line x1="82" y1="38" x2="62" y2="58" stroke="#FB7185" stroke-width="4" stroke-linecap="round" />
          `;
        }

        const svg = `
          <svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">
            <rect x="4" y="4" width="136" height="136" rx="22" fill="#0F172A" stroke="${accent}" stroke-width="4" />
            ${iconSvg}
            <text x="72" y="98" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="#F8FAFC" text-anchor="middle">REQUESTS</text>
            <text x="72" y="122" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="${statusColor}" text-anchor="middle">${status}</text>
          </svg>
        `.trim();

        const image = `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`;
        this.sendToSD({
          event: "setImage",
          context: inst.context,
          payload: { image, target: 0 }
        });
        break;
      }

      case ACTION_VOLUME: {
        const volPct = Math.round((s.volume ?? 0.8) * 100);
        const muted = Boolean(s.muted);
        const accent = muted ? "#EF4444" : "#8B5CF6";
        const valText = muted ? "MUTED" : `${volPct}%`;
        const valColor = muted ? "#EF4444" : "#A78BFA";

        let iconSvg;
        if (muted) {
          iconSvg = `
            <path d="M46 42 L56 42 L68 32 L68 64 L56 54 L46 54 Z" fill="${accent}" />
            <line x1="76" y1="40" x2="92" y2="56" stroke="${accent}" stroke-width="4" stroke-linecap="round" />
            <line x1="92" y1="40" x2="76" y2="56" stroke="${accent}" stroke-width="4" stroke-linecap="round" />
          `;
        } else {
          iconSvg = `
            <path d="M46 42 L56 42 L68 32 L68 64 L56 54 L46 54 Z" fill="${accent}" />
            <path d="M76 38 C82 44 82 52 76 58" stroke="#A78BFA" stroke-width="4" fill="none" stroke-linecap="round" />
            <path d="M83 31 C93 42 93 54 83 65" stroke="#C4B5FD" stroke-width="4" fill="none" stroke-linecap="round" />
          `;
        }

        const barWidth = Math.max(0, Math.min(100, volPct));
        const svg = `
          <svg xmlns="http://www.w3.org/2000/svg" width="144" height="144" viewBox="0 0 144 144">
            <rect x="4" y="4" width="136" height="136" rx="22" fill="#0F172A" stroke="${accent}" stroke-width="4" />
            ${iconSvg}
            <text x="72" y="94" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="#F8FAFC" text-anchor="middle">VOLUME</text>
            <text x="72" y="114" font-family="Segoe UI, Arial, sans-serif" font-size="14" font-weight="700" fill="${valColor}" text-anchor="middle">${valText}</text>
            <rect x="22" y="124" width="100" height="6" rx="3" fill="#334155" />
            <rect x="22" y="124" width="${barWidth}" height="6" rx="3" fill="${accent}" />
          </svg>
        `.trim();

        const image = `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`;
        this.sendToSD({
          event: "setImage",
          context: inst.context,
          payload: { image, target: 0 }
        });

        // Encoder / Stream Deck + rotary dial feedback
        this.sendToSD({
          event: "setFeedback",
          context: inst.context,
          payload: {
            title: "Master Volume",
            value: valText,
            indicator: { value: muted ? 0 : volPct }
          }
        });
        break;
      }
    }
  }
}

if (require.main === module) {
  const plugin = new CrowdDJPlugin();
  plugin.startFromArgs(process.argv.slice(2));
}

module.exports = { CrowdDJPlugin };
