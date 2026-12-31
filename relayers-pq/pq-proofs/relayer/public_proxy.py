# Local http to the public orb-devnet-0 beacon API, which is https only; pq-relayer has no TLS. Usage: public_proxy.py <port>
import json, sys, http.server, urllib.request, urllib.error
PORT, A = int(sys.argv[1]), "https://beacon.orb-devnet-0.ethpandaops.io"
class P(http.server.BaseHTTPRequestHandler):
    protocol_version="HTTP/1.1"
    def do_GET(s):
        r=urllib.request.Request(A+s.path,headers={"accept":s.headers.get("accept","*/*"),"user-agent":"curl/8"})
        try:
            x=urllib.request.urlopen(r,timeout=55); c,b,t=x.status,x.read(),x.headers.get("content-type","")
        except urllib.error.HTTPError as e: c,b,t=e.code,e.read(),""
        except Exception as e: c,b,t=502,str(e).encode(),""
        # Prysm leaves this one out; 32 in presets/mainnet/pq.yaml at eda0e51e.
        if s.path.endswith("/config/spec"): j=json.loads(b); j["data"].setdefault("PTC_SIZE_PQ","32"); b=json.dumps(j).encode()
        s.send_response(c); s.send_header("content-type",t); s.send_header("content-length",str(len(b))); s.end_headers(); s.wfile.write(b)
        print(c,len(b),s.path,flush=True)
    def log_message(s,*a): pass
http.server.ThreadingHTTPServer(("127.0.0.1",PORT),P).serve_forever()
