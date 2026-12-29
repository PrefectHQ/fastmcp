"""Writes access.json: what python FastMCP answers when components and whole
servers have auth checks. Run it where fastmcp is installed, with the path of
the file to write."""
import asyncio, json, sys, logging
import httpx2 as httpx
from fastmcp import FastMCP
from fastmcp.exceptions import AuthorizationError
from fastmcp.server.auth import require_scopes, restrict_tag, require_roles
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
from fastmcp.server.middleware import AuthMiddleware
logging.disable(logging.CRITICAL)
TOK={"none":[],"read":["read"],"write":["write"],"rw":["read","write"],"admin":["read","write","admin"]}
def tokens():
    return {k:{"client_id":k,"scopes":v,"roles":(["boss"] if k=="admin" else "boss" if k=="rw" else 3)} for k,v in TOK.items()}
def boom(ctx): raise RuntimeError("secret detail")
def said(ctx): raise AuthorizationError("only on tuesdays")
def tenant(ctx): return ctx.token is not None and ctx.token.client_id!="read"
roles=require_roles("boss",extract=lambda c:c["roles"])
def build(mw):
    s=FastMCP("t",auth=StaticTokenVerifier(tokens()),middleware=mw)
    def tool(name,**k):
        def f()->str: return name+(k.get("version") or "")
        s.tool(f,name=name,**k)
    tool("open"); tool("write",auth=require_scopes("write")); tool("two",auth=[require_scopes("read"),require_scopes("admin")])
    tool("boom",auth=boom); tool("said",auth=said); tool("tenant",auth=[tenant,require_scopes("write")])
    tool("role",auth=roles); tool("tagged",tags={"secret"}); tool("limited",tags={"secret"},auth=restrict_tag("secret",scopes=["admin"]))
    tool("v",version="1"); tool("v",version="2",auth=require_scopes("write")); tool("v",version="3",auth=require_scopes("admin"))
    tool("w",version="1"); tool("w",version="2",tags={"secret"})
    @s.resource("data://open")
    def r1()->str: return "open"
    @s.resource("data://write",auth=require_scopes("write"))
    def r2()->str: return "write"
    @s.resource("data://{x}/t")
    def t1(x:str)->str: return "t"+x
    @s.resource("data://{x}",auth=require_scopes("admin"))
    def t2(x:str)->str: return "any"+x
    @s.resource("data://tagged",tags={"secret"})
    def r3()->str: return "tagged"
    @s.prompt(name="open")
    def p1()->str: return "open"
    @s.prompt(name="write",auth=require_scopes("write"))
    def p2()->str: return "write"
    @s.prompt(name="tagged",tags={"secret"})
    def p3()->str: return "tagged"
    @s.completion
    def comp(ref,argument,context): return ["one"]
    return s
SERVERS={
 "plain":lambda:[],
 "api":lambda:[AuthMiddleware(auth=require_scopes("read"))],
 "chain":lambda:[AuthMiddleware(auth=restrict_tag("secret",scopes=["write"])),AuthMiddleware(auth=restrict_tag("secret",scopes=["admin","write"]))],
 "gated":lambda:[AuthMiddleware(auth=restrict_tag("secret",scopes=["write"])),AuthMiddleware(auth=tenant),AuthMiddleware(auth=restrict_tag("secret",scopes=["admin"]))],
 "opaque":lambda:[AuthMiddleware(auth=[restrict_tag("secret",scopes=["admin"]),tenant])],
 "said":lambda:[AuthMiddleware(auth=said)],
 "boom":lambda:[AuthMiddleware(auth=boom)],
}
V="2026-07-28"
REQ=[("tools/list",{}),("resources/list",{}),("resources/templates/list",{}),("prompts/list",{})]
REQ+=[("tools/call",{"name":n,"arguments":{}}) for n in ["open","write","two","boom","said","tenant","role","tagged","limited","v","w","missing"]]
REQ+=[("tools/call",{"name":"v","arguments":{},"_meta":{"fastmcp":{"version":x}}}) for x in "1239"]
REQ+=[("tools/call",{"name":"w","arguments":{},"_meta":{"fastmcp":{"version":x}}}) for x in "12"]
REQ+=[("resources/read",{"uri":u}) for u in ["data://open","data://write","data://z/t","data://z","data://tagged","nope://x"]]
REQ+=[("prompts/get",{"name":n}) for n in ["open","write","tagged","missing"]]
REQ+=[("completion/complete",{"ref":r,"argument":{"name":"x","value":"o"}}) for r in [{"type":"ref/prompt","name":"open"},{"type":"ref/prompt","name":"write"},{"type":"ref/prompt","name":"tagged"},{"type":"ref/prompt","name":"missing"},{"type":"ref/resource","uri":"data://{x}/t"},{"type":"ref/resource","uri":"data://{x}"}]]
def shrink(method,msg):
    if "error" in msg: return {"error":{k:msg["error"].get(k) for k in ("code","message")}}
    r=msg["result"]
    if method.endswith("/list"):
        k={"tools/list":"tools","resources/list":"resources","resources/templates/list":"resourceTemplates","prompts/list":"prompts"}[method]
        return {"list":[(i.get("uri") or i.get("uriTemplate") or i["name"])+("@"+i["_meta"]["fastmcp"]["version"] if i.get("_meta",{}).get("fastmcp",{}).get("version") else "") for i in r[k]]}
    if method=="tools/call": return {"isError":r.get("isError",False),"text":r["content"][0]["text"]}
    if method=="resources/read": return {"text":r["contents"][0]["text"]}
    if method=="prompts/get": return {"text":r["messages"][0]["content"]["text"]}
    return {"values":r["completion"]["values"]}
async def main():
    out=[]
    for name,mk in SERVERS.items():
        app=build(mk()).http_app(path="/mcp",stateless_http=True,json_response=True)
        async with app.router.lifespan_context(app):
            async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app),base_url="http://127.0.0.1:8000") as c:
                for tok in TOK:
                    for m,p in REQ:
                        p=json.loads(json.dumps(p)); meta=p.setdefault("_meta",{})
                        meta|={"io.modelcontextprotocol/protocolVersion":V,"io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}}
                        h={"authorization":"Bearer "+tok,"accept":"application/json, text/event-stream","mcp-protocol-version":V,"mcp-method":m}
                        n=p.get("name") or p.get("uri")
                        if n: h["mcp-name"]=n
                        r=await c.post("/mcp",json={"jsonrpc":"2.0","id":1,"method":m,"params":p},headers=h)
                        try: msg=r.json()
                        except Exception: msg=json.loads([l for l in r.text.splitlines() if l.startswith("data:")][-1][5:])
                        q={k:v for k,v in p.items() if k!="_meta"}
                        ver=meta.get("fastmcp",{}).get("version")
                        out.append({"server":name,"token":tok,"method":m,"params":q,**({"version":ver} if ver else {}),"status":r.status_code,"answer":shrink(m,msg)})
    def brief(a):
        if "list" in a: return " ".join(a["list"])
        if "values" in a: return " ".join(a["values"])
        if "error" in a: return f"{a['error']['code']} {a['error']['message']}"
        return ("! " if a.get("isError") else "")+a["text"]
    rows=[{"s":o["server"],"t":o["token"],"m":o["method"],"p":o["params"],"v":o.get("version"),"a":brief(o["answer"])} for o in out]
    open(sys.argv[1],"w").write("["+",\n".join(json.dumps(r,ensure_ascii=False,separators=(",",":")) for r in rows)+"]\n")
    print(len(out))
asyncio.run(main())
