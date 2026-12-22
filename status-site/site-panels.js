// status-page panels that read release records (latest release, release
// list) and the downloads panel, mounted into slots on index.html
addEventListener("DOMContentLoaded", () => {
  const RAW = "https://raw.githubusercontent.com/PrefectHQ/fastmcp/status/";
  ReleaseSite.mount(
    {
      did: "did:plc:lw3xovv4fu42jcxe4vt7glsg",
      pds: "https://pds.prefect.io",
      publication: "at://did:plc:lw3xovv4fu42jcxe4vt7glsg/site.standard.publication/3n4orhalowxlt",
      root: "fastmcp",
      projects: ["fastmcp", "fastmcp-ts", "fastmcp-slim", "fastmcp-tasks", "fastmcp-remote", "fastmcp-events"],
      panels: [
        { type: "latest" },
        { type: "downloads", records: false, stats: RAW + "stats.json", downloads: RAW + "downloads.json" },
        { type: "releases" },
      ],
    },
    { latest: "latest-slot", downloads: "downloads-slot", releases: "releases-slot" },
  );
});
