#!/usr/bin/env python3
# KazumiWeb 前置转发：只补跨域头（含 Range/预检），流式转发，监听 127.0.0.1:8445
import http.client, socketserver
from http.server import BaseHTTPRequestHandler, HTTPServer
UP=('127.0.0.1',8333)
CORS={'Access-Control-Allow-Origin':'*','Access-Control-Allow-Methods':'GET,POST,OPTIONS','Access-Control-Allow-Headers':'*','Access-Control-Expose-Headers':'Content-Length,Content-Range,Content-Type','Access-Control-Max-Age':'86400'}
class H(BaseHTTPRequestHandler):
    protocol_version='HTTP/1.1'
    def log_message(self,*a): pass
    def do_OPTIONS(self):
        self.send_response(204)
        for k,v in CORS.items(): self.send_header(k,v)
        self.send_header('Content-Length','0'); self.end_headers()
    def go(self):
        n=int(self.headers.get('Content-Length') or 0); body=self.rfile.read(n) if n else None
        h={k:v for k,v in self.headers.items() if k.lower() not in ('host','origin','referer','connection','accept-encoding')}
        try:
            c=http.client.HTTPConnection(*UP,timeout=120); c.request(self.command,self.path,body,h); r=c.getresponse()
        except Exception as e:
            self.send_response(502); [self.send_header(k,v) for k,v in CORS.items()]; m=str(e).encode(); self.send_header('Content-Length',str(len(m))); self.end_headers(); self.wfile.write(m); return
        self.send_response(r.status)
        for k,v in r.getheaders():
            if k.lower() in ('transfer-encoding','connection','access-control-allow-origin'): continue
            self.send_header(k,v)
        for k,v in CORS.items(): self.send_header(k,v)
        cl=r.getheader('Content-Length')
        if cl is None: self.send_header('Connection','close'); self.close_connection=True
        self.end_headers()
        try:
            while True:
                b=r.read(65536)
                if not b: break
                self.wfile.write(b)
        except Exception: self.close_connection=True
        c.close()
    do_GET=go; do_POST=go
class S(socketserver.ThreadingMixIn,HTTPServer): daemon_threads=True; allow_reuse_address=True
S(('127.0.0.1',8445),H).serve_forever()
