"""Servidor do monitor do Kindle.

- GET  /            -> pagina para escrever o texto e ver o status/ping do Kindle
- GET  /kindle.png  -> imagem que o Kindle busca (registra a visita)
- GET  /kindle.cmd  -> comando de uso unico para o Kindle (stop | reboot)
- GET  /preview.png -> mesma imagem, sem contar como visita do Kindle
- GET  /api/status  -> JSON com ultima visita, IP e ping
- POST /api/text    -> {"text": "..."}
- POST /api/cmd     -> {"cmd": "stop" | "reboot" | ""}
- POST /api/size    -> {"w": 1072, "h": 1448}

Uso: python server.py   (porta 8090)
"""

import io
import json
import threading
import time
from collections import deque
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont

PORT = 8090
HERE = Path(__file__).parent
FONT = "C:/Windows/Fonts/segoeui.ttf"
FONT_BOLD = "C:/Windows/Fonts/segoeuib.ttf"

lock = threading.Lock()
state = {
    "text": "Kindle monitor OK",
    "w": 1072,
    "h": 1448,
    "cmd": "",
    "updated": time.time(),
    "version": 1,
}
hits = deque(maxlen=50)  # (timestamp, ip, path)
send_ms = deque(maxlen=10)  # tempo para enviar a imagem ao Kindle
_png_cache = {"version": None, "data": b""}


def wrap(draw, text, font, max_w):
    lines = []
    for para in text.split("\n"):
        words = para.split(" ")
        cur = ""
        for word in words:
            test = (cur + " " + word).strip()
            if draw.textlength(test, font=font) <= max_w or not cur:
                cur = test
            else:
                lines.append(cur)
                cur = word
        lines.append(cur)
    return lines


def render():
    with lock:
        if _png_cache["version"] == state["version"]:
            return _png_cache["data"]
        text, w, h, updated, version = (
            state["text"], state["w"], state["h"], state["updated"], state["version"],
        )
    img = Image.new("L", (w, h), 255)
    d = ImageDraw.Draw(img)
    margin = int(w * 0.06)
    footer_h = int(h * 0.05)
    box_w, box_h = w - 2 * margin, h - 2 * margin - footer_h
    # maior fonte que cabe
    size = int(h * 0.12)
    while size > 14:
        font = ImageFont.truetype(FONT_BOLD, size)
        lines = wrap(d, text, font, box_w)
        line_h = int(size * 1.25)
        if line_h * len(lines) <= box_h and all(d.textlength(l, font=font) <= box_w for l in lines):
            break
        size -= 4
    total = line_h * len(lines)
    y = margin + (box_h - total) // 2
    for line in lines:
        lw = d.textlength(line, font=font)
        d.text(((w - lw) / 2, y), line, font=font, fill=0)
        y += line_h
    small = ImageFont.truetype(FONT, max(18, int(h * 0.018)))
    foot = "atualizado " + time.strftime("%d/%m %H:%M:%S", time.localtime(updated))
    d.line((margin, h - margin - footer_h // 2, w - margin, h - margin - footer_h // 2), fill=0, width=2)
    d.text((margin, h - margin - footer_h // 3), foot, font=small, fill=0)
    buf = io.BytesIO()
    img.save(buf, "PNG")
    data = buf.getvalue()
    with lock:
        _png_cache.update(version=version, data=data)
    return data


PAGE = (HERE / "index.html")


class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def send(self, code, body, ctype):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)

    def json(self, obj, code=200):
        self.send(code, json.dumps(obj).encode(), "application/json")

    def do_GET(self):
        path = self.path.split("?")[0]
        if path == "/":
            self.send(200, PAGE.read_bytes(), "text/html; charset=utf-8")
        elif path == "/kindle.png":
            with lock:
                hits.append((time.time(), self.client_address[0], "png"))
            t0 = time.perf_counter()
            self.send(200, render(), "image/png")
            self.wfile.flush()
            with lock:
                send_ms.append((time.perf_counter() - t0) * 1000)
        elif path == "/kindle.cmd":
            with lock:
                hits.append((time.time(), self.client_address[0], "cmd"))
                cmd, state["cmd"] = state["cmd"], ""
            self.send(200, cmd.encode(), "text/plain")
        elif path == "/preview.png":
            self.send(200, render(), "image/png")
        elif path == "/api/status":
            now = time.time()
            with lock:
                last = hits[-1] if hits else None
                count = len(hits)
                pngs = [t for t, _, p in hits if p == "png"][-11:]
                gaps = [b - a for a, b in zip(pngs, pngs[1:])]
                self.json({
                    "text": state["text"], "w": state["w"], "h": state["h"],
                    "pending_cmd": state["cmd"],
                    "last_seen_ago": None if not last else round(now - last[0], 1),
                    "kindle_ip": None if not last else last[1],
                    "hits": count,
                    "interval_s": round(sum(gaps) / len(gaps), 2) if gaps else None,
                    "send_ms": round(sum(send_ms) / len(send_ms), 1) if send_ms else None,
                    "recent": [
                        {"ago": round(now - t, 1), "ip": ip, "path": p} for t, ip, p in list(hits)[-8:][::-1]
                    ],
                })
        else:
            self.send(404, b"not found", "text/plain")

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        try:
            body = json.loads(self.rfile.read(n) or b"{}")
        except json.JSONDecodeError:
            return self.json({"error": "json invalido"}, 400)
        path = self.path.split("?")[0]
        with lock:
            if path == "/api/text":
                state["text"] = str(body.get("text", ""))[:2000] or " "
            elif path == "/api/cmd":
                cmd = str(body.get("cmd", ""))
                if cmd not in ("", "stop", "reboot"):
                    return self.json({"error": "cmd invalido"}, 400)
                state["cmd"] = cmd
                return self.json({"ok": True})
            elif path == "/api/size":
                state["w"] = max(200, min(3000, int(body.get("w", state["w"]))))
                state["h"] = max(200, min(3000, int(body.get("h", state["h"]))))
            else:
                return self.json({"error": "rota"}, 404)
            state["updated"] = time.time()
            state["version"] += 1
        self.json({"ok": True})


if __name__ == "__main__":
    srv = ThreadingHTTPServer(("0.0.0.0", PORT), Handler)
    print(f"kindle-monitor em http://localhost:{PORT}", flush=True)
    srv.serve_forever()
