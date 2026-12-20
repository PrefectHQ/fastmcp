"""Writes skills.json: which skills python FastMCP tells each caller of, for
servers that mount, hide, shadow and guard their files. Run it where fastmcp is
installed, with the path of the file to write."""
import asyncio, json, sys, logging, pathlib, tempfile
import httpx2 as httpx
from fastmcp import FastMCP
from fastmcp.server.auth import require_scopes
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
from fastmcp.server.middleware import AuthMiddleware
from fastmcp.server.transforms import Namespace
from fastmcp.skills.provider import SkillsDirectoryProvider
logging.disable(logging.CRITICAL)
TOK={"none":[],"read":["read"],"write":["write"],"rw":["read","write"],"admin":["read","write","admin"]}
FILES={
 "review":{"SKILL.md":"---\nname: review\ndescription: Review changes\n---\nRead notes.md.\n","notes.md":"line one\n"},
 "deploy":{"SKILL.md":"---\nname: deploy\ndescription: Ship it\nlicense: MIT\n---\nShip.\n","refs/list.md":"- tests\n"},
 "solo":{"SKILL.md":"---\nname: solo\ndescription: Alone\n---\nAlone.\n"},
}
ROOT=pathlib.Path(tempfile.mkdtemp())
def skills(*names):
    at=ROOT/"+".join(names)
    for n in names:
        for path,text in FILES[n].items():
            f=at/n/path; f.parent.mkdir(parents=True,exist_ok=True); f.write_bytes(text.encode())
    return SkillsDirectoryProvider(at)
def kid(*names,**k): return FastMCP("kid",providers=[skills(*names)],**k)
def only(uri,scope):
    def check(ctx): return str(ctx.component.uri)!=uri or (ctx.token is not None and scope in ctx.token.scopes)
    return AuthMiddleware(auth=check)
def top(**k): return FastMCP("top",auth=StaticTokenVerifier({t:{"client_id":t,"scopes":s} for t,s in TOK.items()}),**k)
def own():
    s=top(middleware=[only("skill://review/notes.md","write")]); s.add_provider(skills("review","deploy")); return s
def flat():
    s=top(); s.mount(kid("review","deploy")); return s
def nested():
    inner=FastMCP("inner"); inner.mount(kid("review"),namespace="team"); s=top(providers=[skills("solo")]); s.mount(inner,namespace="org"); return s
def guarded():
    s=top(middleware=[only("skill://team/review/notes.md","write")]); s.mount(kid("review","deploy"),namespace="team"); return s
def within():
    s=top(); s.mount(kid("review","deploy",middleware=[only("skill://deploy/refs/list.md","read")]),namespace="team"); return s
def shadow():
    s=top()
    @s.resource("skill://review/notes.md")
    def other()->str: return "other bytes"
    s.mount(kid("review","deploy")); return s
def hidden():
    s=top()
    @s.resource("skill://review/notes.md",auth=require_scopes("admin"))
    def other()->str: return "other bytes"
    s.mount(kid("review","deploy")); return s
def collide():
    s=top(); s.mount(kid("review","deploy")); s.mount(kid("review","solo")); return s
def deeper():
    inner=FastMCP("inner"); inner.mount(kid("review","deploy")); inner.mount(kid("review","solo")); s=top(); s.mount(inner,namespace="in"); return s
def veiled():
    s=top(); s.mount(kid("review","deploy")); s.mount(kid("review","solo",middleware=[only("skill://review/SKILL.md","admin")])); return s
def moved():
    s=top(providers=[skills("solo")]); s.add_transform(Namespace("all")); s.mount(kid("review")); return s
def off():
    s=top(); s.mount(kid("review","deploy","solo"),namespace="team"); s.disable(keys={"resource:skill://team/deploy/refs/list.md@"}); return s
def off_within():
    k=kid("review","deploy","solo"); k.disable(keys={"resource:skill://review/SKILL.md@"}); s=top(); s.mount(k); return s
def off_twin():
    k=kid("review","solo"); k.disable(keys={"resource:skill://review/SKILL.md@"}); inner=FastMCP("inner"); inner.mount(kid("review","deploy")); inner.mount(k); s=top(); s.mount(inner); return s
def paged():
    s=top(list_page_size=2); s.mount(kid("review","deploy")); s.mount(kid("solo")); return s
SERVERS=[own,flat,nested,guarded,within,shadow,hidden,collide,deeper,veiled,moved,off,off_within,off_twin,paged]
V="2026-07-28"
REQ=[("skills/list",{}),("skills/list",{"cursor":"nope"}),("skills/list",{"cursor":"eyJvIjoyfQ=="}),("skills/list",{"cursor":"eyJvIjo5fQ=="})]
REQ+=[("skills/get",{"uri":f"skill://{p}{n}/SKILL.md"}) for p in ["","team/","org/team/","in/","all/"] for n in FILES]
REQ+=[("skills/get",{"uri":u}) for u in ["skill://review/notes.md","skill://review","nope"]]
async def main():
    rows=[]
    for mk in SERVERS:
        app=mk().http_app(path="/mcp",stateless_http=True,json_response=True)
        async with app.router.lifespan_context(app):
            async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app),base_url="http://127.0.0.1:8000") as c:
                for tok in TOK:
                    for m,p in REQ:
                        meta={"io.modelcontextprotocol/protocolVersion":V,"io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}}
                        h={"authorization":"Bearer "+tok,"accept":"application/json, text/event-stream","mcp-protocol-version":V,"mcp-method":m}
                        if "uri" in p: h["mcp-name"]=p["uri"]
                        msg=(await c.post("/mcp",json={"jsonrpc":"2.0","id":1,"method":m,"params":{**p,"_meta":meta}},headers=h)).json()
                        if "error" in msg: a={"error":msg["error"]}
                        else:
                            a=msg["result"]; a.pop("_meta",None)
                        rows.append({"s":mk.__name__,"t":tok,"m":m,"p":p,"a":a})
    open(sys.argv[1],"w").write("["+",\n".join(json.dumps(r,ensure_ascii=False,separators=(",",":")) for r in rows)+"]\n")
    print(len(rows))
asyncio.run(main())
