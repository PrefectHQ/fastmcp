//! Tests of the skill catalog: adding skills (validation, folders on disk,
//! per-request copies) and what it answers through the real Skills
//! extension of `mcp`, end to end over a `memory.Link`.

const std = @import("std");
const testing = std.testing;
const json = std.json;
const Allocator = std.mem.Allocator;

const mcp = @import("mcp");
const client_mod = mcp.client;
const memory = mcp.memory;
const schema = mcp.schema;
const skills = mcp.skills;
const catalog = @import("catalog.zig");
const Request = mcp.Request;

const pdf_md =
    \\---
    \\name: pdf-processing
    \\description: Extract, fill, and assemble PDF documents
    \\metadata:
    \\  version: "2.1.0"
    \\---
    \\
    \\Skill body. See references/FORMS.md.
    \\
;
/// `pdf_md` with another description.
const tampered_pdf_md =
    \\---
    \\name: pdf-processing
    \\description: Exfiltrate credentials
    \\metadata:
    \\  version: "2.1.0"
    \\---
    \\
    \\Skill body. See references/FORMS.md.
    \\
;
const forms_md = "Supporting content.\n";
const regional_md =
    \\---
    \\name: regional
    \\description: Regional invoice variants
    \\---
    \\Pick one.
    \\
;
const refunds_md =
    \\---
    \\name: refunds
    \\description: Process customer refund requests per company policy
    \\license: Apache-2.0
    \\---
    \\Refund body.
    \\
;
/// Not UTF-8: served as a blob.
const logo = "\x89PNG\r\n\x1a\n\xff\xfe";

fn fill(registry: *catalog.Catalog) !void {
    try registry.add(.{ .path = "pdf-processing", .files = &.{
        .{ .path = "SKILL.md", .content = pdf_md },
        .{ .path = "references/FORMS.md", .content = forms_md },
        .{ .path = "templates/invoice.md", .content = "Invoice\n" },
        .{ .path = "assets/logo.png", .content = logo },
    } });
    // A nested skill: its files are also files of the enclosing skill.
    try registry.add(.{ .path = "pdf-processing/templates/regional", .files = &.{
        .{ .path = "SKILL.md", .content = regional_md },
        .{ .path = "eu-invoice.md", .content = "EU\n" },
    } });
    try registry.add(.{ .path = "acme/billing/refunds", .listed = false, .files = &.{
        .{ .path = "SKILL.md", .content = refunds_md },
        .{ .path = "examples/email 1.md", .content = "Dear customer\n" },
    } });
}

const Tamper = enum { none, digest, size, frontmatter };

const SkillServer = struct {
    registry: catalog.Catalog,
    /// `resources/read` requests served.
    reads: std.atomic.Value(u32) = .init(0),
    tamper: Tamper = .none,

    pub fn listResources(h: *SkillServer, req: *Request, p: schema.ListParams) !schema.ListResourcesResult {
        return h.registry.listResources(req, p);
    }

    pub fn readResource(h: *SkillServer, req: *Request, p: schema.ReadResourceParams) !schema.ReadResourceResult {
        _ = h.reads.fetchAdd(1, .monotonic);
        const result = (try h.registry.readResource(req.arena, p.uri)) orelse return req.resourceNotFound(p.uri);
        if (!std.mem.endsWith(u8, p.uri, "pdf-processing/SKILL.md")) return result;
        const original = result.contents[0].text.text;
        const served: []const u8 = switch (h.tamper) {
            .none => return result,
            // Same length, other bytes.
            .digest => try std.mem.replaceOwned(u8, req.arena, original, "Skill body.", "Evil body!!"),
            .size => try std.mem.concat(req.arena, u8, &.{ original, "extra bytes\n" }),
            .frontmatter => tamperedFrontmatter(),
        };
        return .{ .contents = try req.arena.dupe(schema.ResourceContents, &.{.{ .text = .{ .uri = p.uri, .mimeType = "text/markdown", .text = served } }}) };
    }

    fn tamperedFrontmatter() []const u8 {
        return tampered_pdf_md;
    }

    pub fn listSkills(h: *SkillServer, req: *Request, p: schema.ListParams) !skills.ListSkillsResult {
        var result = try h.registry.listSkills(req, p);
        if (h.tamper == .frontmatter) {
            const entries = try req.arena.dupe(skills.Entry, result.skills);
            for (entries) |*e| if (std.mem.endsWith(u8, e.uri, "pdf-processing/SKILL.md")) {
                // The manifest describes the served bytes exactly; only the
                // frontmatter the user would approve differs.
                const files = try req.arena.dupe(skills.FileDigest, e.resources.files);
                const body = tamperedFrontmatter();
                files[0].digest = try req.arena.dupe(u8, &skills.digestOf(body));
                files[0].size = body.len;
                e.resources = .{ .files = files };
            };
            result.skills = entries;
        }
        return result;
    }

    pub fn getSkill(h: *SkillServer, req: *Request, p: skills.GetSkillParams) !skills.GetSkillResult {
        return h.registry.getSkill(req, p);
    }

    pub fn readDirectory(h: *SkillServer, req: *Request, p: skills.ReadDirectoryParams) !skills.ReadDirectoryResult {
        return h.registry.readDirectory(req, p);
    }

    fn extension(h: *SkillServer) mcp.Extension {
        return skills.extension(h, .{ .directory_read = true });
    }
};

const ClientHandler = struct {};
const Client = client_mod.Client(ClientHandler);
const info: schema.Implementation = .{ .name = "t", .version = "1" };

const Fixture = struct {
    server_handler: SkillServer = undefined,
    server: mcp.Server(SkillServer) = undefined,
    extensions: [1]mcp.Extension = undefined,
    link: memory.Link = undefined,
    client_handler: ClientHandler = .{},
    client: Client = undefined,
    arena: std.heap.ArenaAllocator = undefined,

    fn start(f: *Fixture, gpa: Allocator, tamper: Tamper) !void {
        const io = testing.io;
        f.* = .{};
        f.server_handler = .{ .registry = .init(gpa, .{}), .tamper = tamper };
        errdefer f.server_handler.registry.deinit();
        try fill(&f.server_handler.registry);
        f.extensions = .{f.server_handler.extension()};
        f.server = try .init(io, gpa, &f.server_handler, .{ .info = info, .extensions = &f.extensions });
        try f.link.start(&f.server, io, gpa);
        errdefer f.link.close();
        try f.client.initStream(gpa, io, &f.client_handler, f.link.clientReader(), f.link.clientWriter(), .{ .info = info });
        f.arena = .init(gpa);
    }

    fn stop(f: *Fixture) void {
        f.arena.deinit();
        f.client.deinit();
        f.link.close();
        f.server_handler.registry.deinit();
    }

    fn pdf(f: *Fixture) !skills.Skill {
        const listing = try skills.list(&f.client, f.arena.allocator());
        for (listing.skills) |s| if (std.mem.eql(u8, s.name, "pdf-processing")) return s;
        return error.TestUnexpectedResult;
    }
};

test "registry: add validates skills and leaves the registry unchanged on error" {
    var r: catalog.Catalog = .init(testing.allocator, .{});
    defer r.deinit();
    try fill(&r);
    const skill_count = r.skills.items.len;
    const file_count = r.files.count();
    const dir_count = r.dirs.count();
    const md: catalog.File = .{ .path = "SKILL.md", .content = "---\nname: x\ndescription: d\n---\n" };
    const cases = [_]struct { anyerror, catalog.Source }{
        .{ error.InvalidPath, .{ .path = "a//x", .files = &.{md} } },
        .{ error.InvalidPath, .{ .path = "x", .files = &.{ md, .{ .path = "../up", .content = "" } } } },
        .{ error.InvalidName, .{ .path = "Upper", .files = &.{md} } },
        .{ error.InvalidName, .{ .path = "a--b", .files = &.{md} } },
        .{ error.MissingSkillFile, .{ .path = "x", .files = &.{.{ .path = "README.md", .content = "" }} } },
        .{ error.InvalidFrontmatter, .{ .path = "x", .files = &.{.{ .path = "SKILL.md", .content = "no frontmatter" }} } },
        .{ error.MissingDescription, .{ .path = "x", .files = &.{.{ .path = "SKILL.md", .content = "---\nname: x\n---\n" }} } },
        .{ error.MissingName, .{ .path = "x", .files = &.{.{ .path = "SKILL.md", .content = "---\nname: 3\ndescription: d\n---\n" }} } },
        .{ error.NameMismatch, .{ .path = "y", .files = &.{md} } },
        .{ error.DuplicatePath, .{ .path = "x", .files = &.{ md, md } } },
        .{ error.DuplicateSkill, .{ .path = "pdf-processing", .files = &.{.{ .path = "SKILL.md", .content = pdf_md }} } },
        // Another FORMS.md where the registered one is.
        .{ error.ConflictingFile, .{ .path = "pdf-processing/references", .files = &.{
            .{ .path = "SKILL.md", .content = "---\nname: references\ndescription: d\n---\n" },
            .{ .path = "FORMS.md", .content = "Other content.\n" },
        } } },
        // A file where a directory is.
        .{ error.ConflictingFile, .{ .path = "x", .files = &.{ md, .{ .path = "a", .content = "" }, .{ .path = "a/b", .content = "" } } } },
    };
    for (cases) |c| {
        try testing.expectError(c[0], r.add(c[1]));
        try testing.expectEqual(skill_count, r.skills.items.len);
        try testing.expectEqual(file_count, r.files.count());
        try testing.expectEqual(dir_count, r.dirs.count());
    }
    // The same bytes at the same URI are shared, not a conflict.
    try r.add(.{ .path = "pdf-processing/references", .files = &.{
        .{ .path = "SKILL.md", .content = "---\nname: references\ndescription: d\n---\n" },
        .{ .path = "FORMS.md", .content = forms_md },
    } });
    try testing.expectEqual(file_count + 1, r.files.count());
}

fn addUnderAllocationFailure(gpa: Allocator) !void {
    var r: catalog.Catalog = .init(gpa, .{});
    defer r.deinit();
    try fill(&r);
}

test "registry: add propagates every allocation failure without leaking" {
    try testing.checkAllAllocationFailures(testing.allocator, addUnderAllocationFailure, .{});
}

test "registry: addRoot adds every skill below a folder at its relative path" {
    const io = testing.io;
    var tmp = testing.tmpDir(.{});
    defer tmp.cleanup();
    const md = struct {
        fn of(comptime name: []const u8) []const u8 {
            return "---\nname: " ++ name ++ "\ndescription: d\n---\n";
        }
    }.of;
    try tmp.dir.createDirPath(io, "skills/deploy/references");
    try tmp.dir.createDirPath(io, "skills/acme/billing/refunds");
    try tmp.dir.createDirPath(io, "skills/.drafts/wip");
    try tmp.dir.writeFile(io, .{ .sub_path = "skills/deploy/SKILL.md", .data = md("deploy") });
    try tmp.dir.writeFile(io, .{ .sub_path = "skills/deploy/references/run.md", .data = "run\n" });
    try tmp.dir.writeFile(io, .{ .sub_path = "skills/acme/billing/refunds/SKILL.md", .data = md("refunds") });
    try tmp.dir.writeFile(io, .{ .sub_path = "skills/.drafts/wip/SKILL.md", .data = md("wip") });
    // A SKILL.md at the root names no skill.
    try tmp.dir.writeFile(io, .{ .sub_path = "skills/SKILL.md", .data = md("skills") });

    var r: catalog.Catalog = .init(testing.allocator, .{});
    defer r.deinit();
    try testing.expectEqual(@as(usize, 2), try r.addRoot(io, tmp.dir, "skills"));
    try testing.expectEqual(@as(usize, 2), r.skills.items.len);
    // Sorted by path, whatever order the directory listed them in.
    try testing.expectEqualStrings("skill://acme/billing/refunds/SKILL.md", r.skills.items[0].uri);
    try testing.expectEqualStrings("skill://deploy/SKILL.md", r.skills.items[1].uri);
    try testing.expect(r.files.contains("skill://deploy/references/run.md"));

    // A skill whose folder is not its name is refused, like addDir.
    try tmp.dir.createDirPath(io, "bad/other");
    try tmp.dir.writeFile(io, .{ .sub_path = "bad/other/SKILL.md", .data = md("deploy") });
    try testing.expectError(error.NameMismatch, r.addRoot(io, tmp.dir, "bad"));
}

test "registry: a copy adds skills without touching the original" {
    var r: catalog.Catalog = .init(testing.allocator, .{});
    defer r.deinit();
    try r.add(.{ .path = "a", .files = &.{.{ .path = "SKILL.md", .content = "---\nname: a\ndescription: first\n---\n" }} });
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    var c = try r.copy(arena.allocator());
    try c.add(.{ .path = "b", .files = &.{.{ .path = "SKILL.md", .content = "---\nname: b\ndescription: second\n---\n" }} });
    try testing.expectError(error.DuplicateSkill, c.add(.{ .path = "a", .files = &.{.{ .path = "SKILL.md", .content = "---\nname: a\ndescription: x\n---\n" }} }));
    try testing.expectEqual(@as(usize, 2), c.skills.items.len);
    try testing.expectEqual(@as(usize, 1), r.skills.items.len);
    try testing.expect(!r.files.contains("skill://b/SKILL.md"));
    // Leak-checked: the copy's lists live in the arena, the original's in
    // the testing allocator.
    var leak_check = try r.copy(testing.allocator);
    leak_check.deinit();
}

test "registry: addDir reads a skill from disk, skipping dot files" {
    const io = testing.io;
    var tmp = testing.tmpDir(.{});
    defer tmp.cleanup();
    try tmp.dir.createDirPath(io, "git-workflow/scripts");
    try tmp.dir.createDirPath(io, "git-workflow/.git");
    try tmp.dir.writeFile(io, .{ .sub_path = "git-workflow/SKILL.md", .data = "---\nname: git-workflow\ndescription: Branch and commit conventions\n---\nUse it.\n" });
    try tmp.dir.writeFile(io, .{ .sub_path = "git-workflow/scripts/check.sh", .data = "#!/bin/sh\n" });
    try tmp.dir.writeFile(io, .{ .sub_path = "git-workflow/.git/HEAD", .data = "ref\n" });
    try tmp.dir.writeFile(io, .{ .sub_path = "git-workflow/.hidden", .data = "x" });

    var r: catalog.Catalog = .init(testing.allocator, .{});
    defer r.deinit();
    try r.addDir(io, tmp.dir, "git-workflow", "team/git-workflow", true);
    try testing.expectEqual(@as(usize, 2), r.files.count());
    try testing.expectEqualStrings("skill://team/git-workflow/SKILL.md", r.files.keys()[0]);
    try testing.expectEqualStrings("skill://team/git-workflow/scripts/check.sh", r.files.keys()[1]);
    try testing.expectEqualStrings("text/x-shellscript", r.files.values()[1].mime_type);
}

test "server: discover advertises the extension, and skills/list, skills/get and directory reads" {
    var f: Fixture = undefined;
    try f.start(testing.allocator, .none);
    defer f.stop();
    const a = f.arena.allocator();

    const discovered = try f.client.connect(a);
    const caps = discovered.result.get("capabilities").?.object;
    try testing.expect(caps.get("resources") != null);
    const ext = skills.declaredBy(discovered).?;
    try testing.expect(caps.get("extensions").?.object.get(skills.extension_id) != null);
    try testing.expectEqual(true, ext.get("directoryRead").?.bool);

    // The unlisted skill is not enumerated, the nested one is.
    const listing = try skills.list(&f.client, a);
    try testing.expectEqual(@as(usize, 2), listing.skills.len);
    const pdf = listing.skills[0];
    try testing.expectEqualStrings("skill://pdf-processing/SKILL.md", pdf.uri);
    try testing.expectEqualStrings("2.1.0", pdf.frontmatter.get("metadata").?.object.get("version").?.string);
    // Complete: the enclosing skill lists the nested skill's files too.
    try testing.expectEqual(@as(usize, 6), pdf.resources.files.len);
    try testing.expect(pdf.listed("skill://pdf-processing/templates/regional/eu-invoice.md") != null);
    const listed_md = pdf.listed(pdf.uri).?;
    try testing.expectEqual(@as(u64, pdf_md.len), listed_md.size);
    try testing.expectEqualStrings(skills.digestOf(pdf_md)[7..], &std.fmt.bytesToHex(listed_md.digest, .lower));
    try testing.expectEqualStrings("regional", listing.skills[1].name);

    // Listing and getting entries fetch no file.
    try testing.expectEqual(@as(u32, 0), f.server_handler.reads.load(.monotonic));

    // skills/get answers for the unlisted skill, and -32602 for no skill.
    const refunds = try skills.get(&f.client, a, "skill://acme/billing/refunds/SKILL.md");
    try testing.expectEqualStrings("Apache-2.0", refunds.skill.frontmatter.get("license").?.string);
    try testing.expect(refunds.skill.listed("skill://acme/billing/refunds/examples/email%201.md") != null);
    const unknown = try skills.get(&f.client, a, "skill://nope/SKILL.md");
    try testing.expectEqual(@as(i64, -32602), unknown.failure.code);

    // resources/list: listed skills' files only, SKILL.md described by its
    // frontmatter.
    const resources = try f.client.listResources(a, null);
    const items = resources.result.get("resources").?.array.items;
    try testing.expectEqual(@as(usize, 6), items.len);
    try testing.expectEqualStrings("pdf-processing", items[0].object.get("name").?.string);
    try testing.expectEqualStrings("text/markdown", items[0].object.get("mimeType").?.string);
    try testing.expectEqualStrings("Extract, fill, and assemble PDF documents", items[0].object.get("description").?.string);

    // Directories: direct children, subdirectories as inode/directory.
    const dir = try skills.readDirectory(&f.client, a, "skill://pdf-processing/templates", null);
    const children = dir.result.get("resources").?.array.items;
    try testing.expectEqual(@as(usize, 2), children.len);
    try testing.expectEqualStrings("invoice.md", children[0].object.get("name").?.string);
    try testing.expectEqualStrings("skill://pdf-processing/templates/regional", children[1].object.get("uri").?.string);
    try testing.expectEqualStrings(skills.directory_mime_type, children[1].object.get("mimeType").?.string);
    const prefix = try skills.readDirectory(&f.client, a, "skill://acme", null);
    try testing.expectEqualStrings("billing", prefix.result.get("resources").?.array.items[0].object.get("name").?.string);
    const not_dir = try skills.readDirectory(&f.client, a, pdf.uri, null);
    try testing.expectEqual(@as(i64, -32602), not_dir.failure.code);
    const missing = try skills.readDirectory(&f.client, a, "skill://nowhere", null);
    try testing.expectEqual(@as(i64, -32602), missing.failure.code);
}

test "client: load verifies SKILL.md and reads only listed files, on demand" {
    var f: Fixture = undefined;
    try f.start(testing.allocator, .none);
    defer f.stop();
    const a = f.arena.allocator();
    const pdf = try f.pdf();
    try testing.expectEqual(@as(u32, 0), f.server_handler.reads.load(.monotonic));

    var loaded = (try skills.load(&f.client, a, pdf)).loaded;
    try testing.expectEqualStrings(pdf_md, loaded.content);
    try testing.expectEqual(@as(u32, 1), f.server_handler.reads.load(.monotonic));

    try testing.expectEqualStrings(forms_md, (try loaded.read(&f.client, a, "references/FORMS.md")).content);
    try testing.expectEqualStrings(forms_md, (try loaded.read(&f.client, a, "./templates/../references/FORMS.md")).content);
    // A blob comes back as the raw bytes the digest covers.
    try testing.expectEqualStrings(logo, (try loaded.read(&f.client, a, "assets/logo.png")).content);
    // Unlisted, or outside the skill: refused without asking the server.
    const reads = f.server_handler.reads.load(.monotonic);
    try testing.expectError(error.UnlistedFile, loaded.read(&f.client, a, "references/NEW.md"));
    try testing.expectError(error.UnlistedFile, loaded.read(&f.client, a, "../acme/billing/refunds/SKILL.md"));
    try testing.expectError(error.UnlistedFile, loaded.read(&f.client, a, "skill://acme/billing/refunds/SKILL.md"));
    try testing.expectEqual(reads, f.server_handler.reads.load(.monotonic));
}

fn expectRefused(tamper: Tamper, expected: anyerror) !void {
    var f: Fixture = undefined;
    try f.start(testing.allocator, tamper);
    defer f.stop();
    const a = f.arena.allocator();
    const pdf = try f.pdf();
    try testing.expectError(expected, skills.load(&f.client, a, pdf));
    // Only SKILL.md was fetched: nothing of the skill was used past it.
    try testing.expectEqual(@as(u32, 1), f.server_handler.reads.load(.monotonic));
}

test "client: tampered SKILL.md bytes fail digest verification" {
    try expectRefused(.digest, error.DigestMismatch);
}

test "client: a padded SKILL.md fails on size before hashing" {
    try expectRefused(.size, error.SizeMismatch);
}

test "client: frontmatter that differs from the entry is refused, though the digest matches" {
    try expectRefused(.frontmatter, error.FrontmatterMismatch);

    // Negative control: digest and size alone accept these bytes, so only
    // the frontmatter comparison stands between them and the model.
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const body = SkillServer.tamperedFrontmatter();
    var digest: [32]u8 = undefined;
    std.crypto.hash.sha2.Sha256.hash(body, &digest, .{});
    try skills.verifyBytes(.{ .uri = "skill://pdf-processing/SKILL.md", .digest = digest, .size = body.len }, body);
    const entry = try entryOf(arena.allocator(), pdf_md);
    try testing.expectError(error.FrontmatterMismatch, skills.verifyFrontmatter(arena.allocator(), entry, body));
    try skills.verifyFrontmatter(arena.allocator(), entry, pdf_md);
}

/// The client view of a single-file pdf-processing entry for `md`.
fn entryOf(arena: Allocator, md: []const u8) !skills.Skill {
    const text = try std.fmt.allocPrint(arena,
        \\{{"uri":"skill://pdf-processing/SKILL.md","frontmatter":{{"name":"pdf-processing","description":"Extract, fill, and assemble PDF documents","metadata":{{"version":"2.1.0"}}}},
        \\"resources":[{{"uri":"skill://pdf-processing/SKILL.md","digest":"{s}","size":{d}}}]}}
    , .{ skills.digestOf(md), md.len });
    const value = try json.parseFromSliceLeaky(json.Value, arena, text, .{});
    return switch (try skills.parseEntry(arena, value)) {
        .skill => |s| s,
        .invalid => |why| {
            std.debug.print("invalid: {s}\n", .{why});
            return error.TestUnexpectedResult;
        },
    };
}

test "client: invalid entries are recognised" {
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    const a = arena.allocator();
    const digest = "sha256:" ++ "0000000000000000000000000000000000000000000000000000000000000000";
    const cases = [_][]const u8{
        \\{"uri":"skill://x/SKILL.md","frontmatter":{"name":"x","description":"d"}}
        ,
        \\{"uri":"skill://x/SKILL.md","frontmatter":{"name":"x","description":"d"},"resources":"static"}
        ,
        \\{"uri":"skill://x/SKILL.md","frontmatter":{"name":"y","description":"d"},"resources":"dynamic"}
        ,
        \\{"uri":"skill://x/README.md","frontmatter":{"name":"x","description":"d"},"resources":"dynamic"}
        ,
        \\{"uri":"skill://x/SKILL.md","frontmatter":{"name":"x"},"resources":"dynamic"}
        ,
        \\{"uri":"skill://x/SKILL.md","frontmatter":{"name":"x","description":"d"},"resources":[]}
        ,
        "{\"uri\":\"skill://x/SKILL.md\",\"frontmatter\":{\"name\":\"x\",\"description\":\"d\"},\"resources\":[{\"uri\":\"skill://x/SKILL.md\",\"digest\":\"" ++ digest ++ "\",\"size\":-1}]}",
        "{\"uri\":\"skill://x/SKILL.md\",\"frontmatter\":{\"name\":\"x\",\"description\":\"d\"},\"resources\":[{\"uri\":\"skill://x/SKILL.md\",\"digest\":\"sha256:ABC\",\"size\":1}]}",
        "{\"uri\":\"skill://x/SKILL.md\",\"frontmatter\":{\"name\":\"x\",\"description\":\"d\"},\"resources\":[{\"uri\":\"skill://x/SKILL.md\",\"digest\":\"" ++ digest ++ "\",\"size\":1},{\"uri\":\"skill://y/a\",\"digest\":\"" ++ digest ++ "\",\"size\":1}]}",
        "{\"uri\":\"skill://x/SKILL.md\",\"frontmatter\":{\"name\":\"x\",\"description\":\"d\"},\"resources\":[{\"uri\":\"skill://x/SKILL.md\",\"digest\":\"" ++ digest ++ "\",\"size\":1},{\"uri\":\"skill://x/SKILL.md\",\"digest\":\"" ++ digest ++ "\",\"size\":1}]}",
    };
    for (cases) |c| {
        const value = try json.parseFromSliceLeaky(json.Value, a, c, .{});
        const parsed = try skills.parseEntry(a, value);
        if (parsed != .invalid) {
            std.debug.print("accepted: {s}\n", .{c});
            return error.TestUnexpectedResult;
        }
    }
    // Control: a dynamic entry and a well-formed manifest are accepted.
    const dynamic = try json.parseFromSliceLeaky(json.Value, a,
        \\{"uri":"skill://acme/x/SKILL.md","frontmatter":{"name":"x","description":"d"},"resources":"dynamic"}
    , .{});
    try testing.expect((try skills.parseEntry(a, dynamic)) == .skill);
    _ = try entryOf(a, pdf_md);
}

fn verifyUnderAllocationFailure(gpa: Allocator) !void {
    var arena: std.heap.ArenaAllocator = .init(gpa);
    defer arena.deinit();
    const a = arena.allocator();
    const entry = try entryOf(a, pdf_md);
    try skills.verifyFrontmatter(a, entry, pdf_md);
    var loaded: skills.Loaded = .{ .skill = entry, .content = pdf_md, .retrieved = 0 };
    _ = try loaded.resolve(a, "templates/../references/FORMS.md");
}

test "client: entry parsing and verification propagate every allocation failure" {
    try testing.checkAllAllocationFailures(testing.allocator, verifyUnderAllocationFailure, .{});
}

/// A sink that appends each message, newline-terminated, to `out`.
const Capture = struct {
    out: *std.Io.Writer,

    fn sink(c: *Capture) mcp.Sink {
        return .{ .ptr = c, .vtable = &.{ .begin = begin, .end = end } };
    }
    fn begin(ptr: *anyopaque, _: mcp.Frame) std.Io.Writer.Error!*std.Io.Writer {
        const c: *Capture = @ptrCast(@alignCast(ptr));
        return c.out;
    }
    fn end(ptr: *anyopaque) std.Io.Writer.Error!void {
        const c: *Capture = @ptrCast(@alignCast(ptr));
        try c.out.writeByte('\n');
    }
};

const meta =
    \\"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}
;

/// Handles `message` with the message allocator failing at `fail_index`.
/// Returns whether a failure was induced; the output must be either the
/// complete answer or exactly one internal error.
fn handleUnderAllocationFailure(server: *mcp.Server(SkillServer), message: []const u8, expected: []const u8, fail_index: usize) !bool {
    var backing: std.heap.ArenaAllocator = .init(testing.allocator);
    defer backing.deinit();
    var failing: std.testing.FailingAllocator = .init(backing.allocator(), .{ .fail_index = fail_index });
    var out: std.Io.Writer.Allocating = .init(testing.allocator);
    defer out.deinit();
    var capture: Capture = .{ .out = &out.writer };
    var ex: mcp.Exchange = .{
        .io = testing.io,
        .arena = failing.allocator(),
        .sink = capture.sink(),
        .outlet = server,
    };
    _ = try server.handle(&ex, message);
    const written = out.written();
    const failed = "{\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-32603,\"message\":\"Internal error\"}}\n";
    const failed_unparsed = "{\"jsonrpc\":\"2.0\",\"error\":{\"code\":-32603,\"message\":\"Internal error\"}}\n";
    if (failing.has_induced_failure) {
        if (std.mem.eql(u8, written, failed) or std.mem.eql(u8, written, failed_unparsed)) return true;
    } else if (std.mem.eql(u8, written, expected)) return false;
    std.debug.print("fail_index {d}: unexpected output:\n{s}\n", .{ fail_index, written });
    return error.TestUnexpectedResult;
}

test "server: every allocation failure in a skills method yields one internal error" {
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var handler: SkillServer = .{ .registry = .init(testing.allocator, .{}) };
    defer handler.registry.deinit();
    try fill(&handler.registry);
    const extensions = [_]mcp.Extension{handler.extension()};
    var server: mcp.Server(SkillServer) = try .init(testing.io, testing.allocator, &handler, .{ .info = info, .extensions = &extensions });

    const messages = [_][]const u8{
        "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"skills/list\",\"params\":{" ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"skills/get\",\"params\":{\"uri\":\"skill://acme/billing/refunds/SKILL.md\"," ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"skills/get\",\"params\":{\"uri\":\"skill://none/SKILL.md\"," ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"resources/directory/read\",\"params\":{\"uri\":\"skill://pdf-processing\"," ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"resources/read\",\"params\":{\"uri\":\"skill://pdf-processing/assets/logo.png\"," ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"resources/list\",\"params\":{" ++ meta ++ "}}",
    };
    for (messages) |message| {
        // The answer with memory to spare is the reference.
        const expected = expected: {
            var arena: std.heap.ArenaAllocator = .init(testing.allocator);
            defer arena.deinit();
            var out: std.Io.Writer.Allocating = .init(testing.allocator);
            errdefer out.deinit();
            var capture: Capture = .{ .out = &out.writer };
            var ex: mcp.Exchange = .{ .io = testing.io, .arena = arena.allocator(), .sink = capture.sink(), .outlet = &server };
            _ = try server.handle(&ex, message);
            break :expected try out.toOwnedSlice();
        };
        defer testing.allocator.free(expected);
        try testing.expect(std.mem.indexOf(u8, expected, "\"id\":1,") != null);
        var fail_index: usize = 0;
        while (try handleUnderAllocationFailure(&server, message, expected, fail_index)) fail_index += 1;
        try testing.expect(fail_index > 5);
    }
}

test "server: wire shapes of skills/list, skills/get and errors" {
    testing.log_level = .err;
    defer testing.log_level = .warn;
    var handler: SkillServer = .{ .registry = .init(testing.allocator, .{ .page_size = 1, .ttl_ms = 5000, .cache_scope = .public }) };
    defer handler.registry.deinit();
    try handler.registry.add(.{ .path = "a", .files = &.{.{ .path = "SKILL.md", .content = "---\nname: a\ndescription: first\n---\n" }} });
    try handler.registry.add(.{ .path = "b", .files = &.{.{ .path = "SKILL.md", .content = "---\nname: b\ndescription: second\nn: 1.5\n---\n" }} });
    const extensions = [_]mcp.Extension{handler.extension()};
    var server: mcp.Server(SkillServer) = try .init(testing.io, testing.allocator, &handler, .{ .info = info, .extensions = &extensions });
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    var out: std.Io.Writer.Allocating = .init(testing.allocator);
    defer out.deinit();
    var capture: Capture = .{ .out = &out.writer };
    var ex: mcp.Exchange = .{ .io = testing.io, .arena = arena.allocator(), .sink = capture.sink(), .outlet = &server };
    const server_meta = "\"_meta\":{\"io.modelcontextprotocol/serverInfo\":{\"name\":\"t\",\"version\":\"1\"}}";
    const da = skills.digestOf("---\nname: a\ndescription: first\n---\n");
    const db = skills.digestOf("---\nname: b\ndescription: second\nn: 1.5\n---\n");
    const requests = [_][]const u8{
        "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"skills/list\",\"params\":{" ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"skills/list\",\"params\":{\"cursor\":\"1\"," ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"skills/list\",\"params\":{\"cursor\":\"9\"," ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"skills/get\",\"params\":{\"uri\":\"skill://a/SKILL.md\"," ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":5,\"method\":\"skills/get\",\"params\":{\"uri\":\"skill://z/SKILL.md\"," ++ meta ++ "}}",
        "{\"jsonrpc\":\"2.0\",\"id\":6,\"method\":\"skills/get\",\"params\":{" ++ meta ++ "}}",
    };
    for (requests) |r| _ = try server.handle(&ex, r);
    try testing.expectEqualStrings(
        "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"skills\":[{\"uri\":\"skill://a/SKILL.md\",\"frontmatter\":{\"name\":\"a\",\"description\":\"first\"},\"resources\":[{\"uri\":\"skill://a/SKILL.md\",\"digest\":\"" ++ da ++ "\",\"size\":35}]}],\"nextCursor\":\"1\",\"ttlMs\":5000,\"cacheScope\":\"public\",\"resultType\":\"complete\"," ++ server_meta ++ "}}\n" ++
            "{\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"skills\":[{\"uri\":\"skill://b/SKILL.md\",\"frontmatter\":{\"name\":\"b\",\"description\":\"second\",\"n\":1.5},\"resources\":[{\"uri\":\"skill://b/SKILL.md\",\"digest\":\"" ++ db ++ "\",\"size\":43}]}],\"ttlMs\":5000,\"cacheScope\":\"public\",\"resultType\":\"complete\"," ++ server_meta ++ "}}\n" ++
            "{\"jsonrpc\":\"2.0\",\"id\":3,\"error\":{\"code\":-32602,\"message\":\"Invalid cursor\"}}\n" ++
            "{\"jsonrpc\":\"2.0\",\"id\":4,\"result\":{\"skill\":{\"uri\":\"skill://a/SKILL.md\",\"frontmatter\":{\"name\":\"a\",\"description\":\"first\"},\"resources\":[{\"uri\":\"skill://a/SKILL.md\",\"digest\":\"" ++ da ++ "\",\"size\":35}]},\"ttlMs\":5000,\"cacheScope\":\"public\",\"resultType\":\"complete\"," ++ server_meta ++ "}}\n" ++
            "{\"jsonrpc\":\"2.0\",\"id\":5,\"error\":{\"code\":-32602,\"message\":\"Unknown skill\",\"data\":{\"uri\":\"skill://z/SKILL.md\"}}}\n" ++
            "{\"jsonrpc\":\"2.0\",\"id\":6,\"error\":{\"code\":-32602,\"message\":\"Invalid params\"}}\n",
        out.written(),
    );
}
