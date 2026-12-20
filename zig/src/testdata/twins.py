"""Writes twins.json: what python FastMCP answers when a component is kept from
the caller, or disabled, and a mounted server has one of the same name. Run it
where fastmcp is installed, with the path of the file to write."""
import asyncio, json, sys, logging
import httpx2 as httpx
from fastmcp import FastMCP
from fastmcp.server.auth import require_scopes
from fastmcp.server.auth.providers.jwt import StaticTokenVerifier
logging.disable(logging.CRITICAL)
TOK={"none":[],"admin":["admin"]}
ADMIN=require_scopes("admin")
def fill(s,who,**k):
    @s.tool(name="same",**k)
    def a()->str: return who
    @s.resource("data://same",**k)
    def b()->str: return who
    @s.resource("data://same/{x}",**k)
    def c(x:str)->str: return who
    @s.prompt(name="same",**k)
    def d()->str: return who
def build(top,kid):
    k=FastMCP("kid"); fill(k,"kid",**kid)
    s=FastMCP("top",auth=StaticTokenVerifier({t:{"client_id":t,"scopes":x} for t,x in TOK.items()}))
    for v in top: fill(s,"top"+(v.get("version") or ""),**v)
    s.mount(k); return s
def off(s): s.disable(tags={"off"}); return s
SERVERS={
 "kept":lambda:build([{"auth":ADMIN}],{}),
 "off":lambda:off(build([{"tags":{"off"}}],{})),
 "off_kept":lambda:off(build([{"tags":{"off"}}],{"auth":ADMIN})),
 "older":lambda:build([{"version":"2","auth":ADMIN}],{"version":"1"}),
 "equal":lambda:build([{"version":"2","auth":ADMIN},{"version":"1"}],{"version":"2"}),
 "off_older":lambda:off(build([{"version":"2","tags":{"off"}}],{"version":"1"})),
 "off_equal":lambda:off(build([{"version":"2","tags":{"off"}},{"version":"1"}],{"version":"2"})),
}
V="2026-07-28"
REQ=[("tools/call",{"name":"same","arguments":{}}),("resources/read",{"uri":"data://same"}),("resources/read",{"uri":"data://same/x"}),("prompts/get",{"name":"same"})]
async def main():
    rows=[]
    for name,mk in SERVERS.items():
        app=mk().http_app(path="/mcp",stateless_http=True,json_response=True)
        async with app.router.lifespan_context(app):
            async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app),base_url="http://127.0.0.1:8000") as c:
                for tok in TOK:
                    for m,p in REQ:
                        for ver in (None,"1","2"):
                            meta={"io.modelcontextprotocol/protocolVersion":V,"io.modelcontextprotocol/clientInfo":{"name":"t","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}}
                            if ver: meta["fastmcp"]={"version":ver}
                            h={"authorization":"Bearer "+tok,"accept":"application/json, text/event-stream","mcp-protocol-version":V,"mcp-method":m,"mcp-name":p.get("name") or p.get("uri")}
                            r=(await c.post("/mcp",json={"jsonrpc":"2.0","id":1,"method":m,"params":{**p,"_meta":meta}},headers=h)).json()
                            if "error" in r: a=f"{r['error']['code']} {r['error']['message']}"
                            else:
                                r=r["result"]
                                a=("! " if r.get("isError") else "")+r["content"][0]["text"] if m=="tools/call" else r["contents"][0]["text"] if m=="resources/read" else r["messages"][0]["content"]["text"]
                            rows.append({"s":name,"t":tok,"m":m,"p":p,"v":ver,"a":a})
    open(sys.argv[1],"w").write("["+",\n".join(json.dumps(r,separators=(",",":")) for r in rows)+"]\n")
    print(len(rows))
asyncio.run(main())
