// Deploy to Cloudflare Workers as "gemini-mcp-relay"
// Permanent fixed URL: https://gemini-mcp-relay.<your-subdomain>.workers.dev
// Durable Object binding: TUNNEL_HUB (class TunnelHub, SQLite-backed)
// Secret binding: RELAY_ADMIN_TOKEN

import { DurableObject } from "cloudflare:workers";

const REQ_CHUNK_BYTES = 128 * 1024;

function timingSafeEqual(a, b) {
  const enc = new TextEncoder();
  const ab = enc.encode(String(a || ""));
  const bb = enc.encode(String(b || ""));
  if (ab.length !== bb.length || ab.length === 0) return false;
  let diff = 0;
  for (let i = 0; i < ab.length; i++) diff |= ab[i] ^ bb[i];
  return diff === 0;
}

function bytesToBase64(bytes) {
  if (!bytes || bytes.length === 0) return "";
  let binary = "";
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode.apply(null, bytes.subarray(i, i + chunk));
  }
  return btoa(binary);
}

function base64ToBytes(b64) {
  if (!b64) return new Uint8Array(0);
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

export class TunnelHub extends DurableObject {
  constructor(ctx, env) {
    super(ctx, env);
    this.pending = new Map();
    this.ctx.setWebSocketAutoResponse(new WebSocketRequestResponsePair("ping", "pong"));
  }

  async fetch(request) {
    const url = new URL(request.url);

    if (url.pathname === "/__tunnel") {
      if ((request.headers.get("upgrade") || "").toLowerCase() !== "websocket") {
        return new Response("Expected WebSocket", { status: 426 });
      }
      const auth = request.headers.get("authorization") || "";
      const token = auth.startsWith("Bearer ") ? auth.slice(7).trim() : "";
      if (!this.env.RELAY_ADMIN_TOKEN || !timingSafeEqual(token, this.env.RELAY_ADMIN_TOKEN)) {
        return new Response("Unauthorized", { status: 401 });
      }
      for (const old of this.ctx.getWebSockets("tunnel")) {
        try { old.close(1000, "replaced"); } catch {}
      }
      const pair = new WebSocketPair();
      const [client, server] = Object.values(pair);
      this.ctx.acceptWebSocket(server, ["tunnel"]);
      return new Response(null, { status: 101, webSocket: client });
    }

    if (url.pathname === "/__relay/status") {
      const sockets = this.ctx.getWebSockets("tunnel");
      return Response.json({ ok: true, connected: sockets.length > 0, tunnels: sockets.length });
    }

    const sockets = this.ctx.getWebSockets("tunnel");
    if (sockets.length === 0) {
      return Response.json(
        { ok: false, error: "local_hub_offline", message: "Local PC tunnel is not connected." },
        { status: 503 }
      );
    }
    const ws = sockets[sockets.length - 1];
    const reqId = crypto.randomUUID();

    const fwdHeaders = {};
    for (const [k, v] of request.headers.entries()) {
      const lk = k.toLowerCase();
      if (lk === "host" || lk === "connection" || lk === "content-length" || lk.startsWith("cf-")) continue;
      fwdHeaders[k] = v;
    }
    fwdHeaders["x-forwarded-host"] = url.host;
    fwdHeaders["x-forwarded-proto"] = "https";

    let bodyBytes = null;
    if (request.method !== "GET" && request.method !== "HEAD") {
      const buf = new Uint8Array(await request.arrayBuffer());
      if (buf.length > 0) bodyBytes = buf;
    }

    let resolveHead;
    let rejectHead;
    const headPromise = new Promise((res, rej) => {
      resolveHead = res;
      rejectHead = rej;
    });

    const entry = {
      ws,
      headSettled: false,
      resolveHead,
      rejectHead,
      controller: null,
      closed: false,
      queuedChunks: [],
      endedBeforeStream: false,
      errorBeforeStream: null,
      timer: setTimeout(() => {
        if (!entry.headSettled) {
          entry.headSettled = true;
          entry.closed = true;
          this.pending.delete(reqId);
          rejectHead(new Error("Upstream response timeout"));
        }
      }, 180000)
    };

    const stream = new ReadableStream({
      start: (controller) => {
        entry.controller = controller;
        for (const chunk of entry.queuedChunks) {
          controller.enqueue(chunk);
        }
        entry.queuedChunks = [];
        if (entry.errorBeforeStream) {
          controller.error(entry.errorBeforeStream);
        } else if (entry.endedBeforeStream) {
          controller.close();
        }
      },
      cancel: () => {
        entry.closed = true;
        this.pending.delete(reqId);
        try { ws.send(JSON.stringify({ type: "abort", id: reqId })); } catch {}
      }
    });

    this.pending.set(reqId, entry);

    try {
      if (bodyBytes && bodyBytes.length > REQ_CHUNK_BYTES) {
        ws.send(JSON.stringify({
          type: "req",
          id: reqId,
          method: request.method,
          path: url.pathname + url.search,
          headers: fwdHeaders,
          chunked: true
        }));
        for (let i = 0; i < bodyBytes.length; i += REQ_CHUNK_BYTES) {
          ws.send(JSON.stringify({
            type: "req_body",
            id: reqId,
            dataBase64: bytesToBase64(bodyBytes.subarray(i, i + REQ_CHUNK_BYTES))
          }));
        }
        ws.send(JSON.stringify({ type: "req_end", id: reqId }));
      } else {
        ws.send(JSON.stringify({
          type: "req",
          id: reqId,
          method: request.method,
          path: url.pathname + url.search,
          headers: fwdHeaders,
          bodyBase64: bodyBytes ? bytesToBase64(bodyBytes) : ""
        }));
      }
    } catch (err) {
      clearTimeout(entry.timer);
      this.pending.delete(reqId);
      try { ws.send(JSON.stringify({ type: "abort", id: reqId })); } catch {}
      return Response.json({ ok: false, error: "tunnel_send_failed", detail: String(err?.message || err) }, { status: 502 });
    }

    try {
      const head = await headPromise;
      const outHeaders = new Headers();
      if (Array.isArray(head.headers)) {
        for (const [k, v] of head.headers) {
          const lk = String(k).toLowerCase();
          if (lk === "transfer-encoding" || lk === "connection" || lk === "keep-alive") continue;
          outHeaders.append(k, String(v));
        }
      }
      const status = head.status || 200;
      if (status === 204 || status === 205 || status === 304) {
        return new Response(null, { status, headers: outHeaders });
      }
      return new Response(stream, { status, headers: outHeaders });
    } catch (err) {
      return Response.json({ ok: false, error: "upstream_error", detail: String(err?.message || err) }, { status: 502 });
    }
  }

  webSocketMessage(ws, message) {
    if (typeof message !== "string") return;
    if (message === "ping") {
      try { ws.send("pong"); } catch {}
      return;
    }
    let msg;
    try { msg = JSON.parse(message); } catch { return; }
    const entry = this.pending.get(msg.id);
    if (!entry) return;

    if (msg.type === "res_head") {
      if (!entry.headSettled) {
        entry.headSettled = true;
        clearTimeout(entry.timer);
        entry.resolveHead({ status: msg.status || 200, headers: msg.headers || [] });
      }
    } else if (msg.type === "res_chunk") {
      if (entry.closed) return;
      const bytes = base64ToBytes(msg.dataBase64 || "");
      if (bytes.length > 0) {
        if (entry.controller) {
          try { entry.controller.enqueue(bytes); } catch {}
        } else {
          entry.queuedChunks.push(bytes);
        }
      }
    } else if (msg.type === "res_end") {
      clearTimeout(entry.timer);
      this.pending.delete(msg.id);
      if (!entry.headSettled) {
        entry.headSettled = true;
        entry.resolveHead({ status: 204, headers: [] });
      }
      if (!entry.closed) {
        entry.closed = true;
        if (entry.controller) {
          try { entry.controller.close(); } catch {}
        } else {
          entry.endedBeforeStream = true;
        }
      }
    } else if (msg.type === "res_err") {
      clearTimeout(entry.timer);
      this.pending.delete(msg.id);
      const err = new Error(msg.error || "Upstream error");
      if (!entry.headSettled) {
        entry.headSettled = true;
        entry.closed = true;
        entry.rejectHead(err);
      } else if (!entry.closed) {
        entry.closed = true;
        if (entry.controller) {
          try { entry.controller.error(err); } catch {}
        } else {
          entry.errorBeforeStream = err;
        }
      }
    }
  }

  failPendingForSocket(ws) {
    for (const [id, entry] of this.pending.entries()) {
      if (ws && entry.ws !== ws) continue;
      clearTimeout(entry.timer);
      const err = new Error("Tunnel disconnected");
      if (!entry.headSettled) {
        entry.headSettled = true;
        entry.rejectHead(err);
      } else if (!entry.closed) {
        if (entry.controller) {
          try { entry.controller.error(err); } catch {}
        } else {
          entry.errorBeforeStream = err;
        }
      }
      entry.closed = true;
      this.pending.delete(id);
    }
  }

  webSocketClose(ws) {
    this.failPendingForSocket(ws);
  }

  webSocketError(ws) {
    this.failPendingForSocket(ws);
  }
}

export default {
  async fetch(request, env) {
    const id = env.TUNNEL_HUB.idFromName("primary");
    const stub = env.TUNNEL_HUB.get(id);
    return stub.fetch(request);
  }
};
