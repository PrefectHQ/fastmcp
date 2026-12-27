// status-page panels that read records from the PDS (latest release, release
// list, security advisories) and the downloads panel, mounted into slots on
// index.html
addEventListener("DOMContentLoaded", () => {
  const RAW = "https://raw.githubusercontent.com/PrefectHQ/fastmcp/status/";
  ReleaseSite.mount(
    {
      did: "did:plc:lw3xovv4fu42jcxe4vt7glsg",
      pds: "https://pds.prefect.io",
      publication: "at://did:plc:lw3xovv4fu42jcxe4vt7glsg/site.standard.publication/3n4orhalowxlt",
      root: "fastmcp",
      projects: ["fastmcp", "fastmcp-ts", "fastmcp-go", "fastmcp-sdk", "fastmcp-zig", "fastmcp-slim", "fastmcp-tasks", "fastmcp-remote", "fastmcp-events"],
      panels: [
        { type: "latest" },
        { type: "downloads", records: false, stats: RAW + "stats.json", downloads: RAW + "downloads.json" },
        { type: "advisories", records: false, collection: "io.prefect.security.advisory", repo: "PrefectHQ/fastmcp" },
        { type: "releases" },
      ],
    },
    { latest: "latest-slot", downloads: "downloads-slot", advisories: "advisories-slot", releases: "releases-slot" },
  );
});
