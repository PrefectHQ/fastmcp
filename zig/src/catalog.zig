//! A skill catalog: skills held in memory (added from bytes, a directory on
//! disk, or a folder of them), with their manifests computed, answering the
//! Skills extension (SEP-2640) and serving their files as resources. This
//! is the storage half of skills that `mcp.skills` leaves to the server, as
//! python FastMCP's skills provider sits on the python SDK's plumbing.
//!
//! `fastmcp.Server` builds one from `.skills`, `.skill_dirs` and
//! `.load_skills`; a server written against `mcp` directly can use it too:
//!
//! ```zig
//! var catalog: fastmcp.skills.Catalog = .init(gpa, .{});
//! defer catalog.deinit();
//! _ = try catalog.addRoot(io, std.Io.Dir.cwd(), "skills");
//! // Options: .extensions = &.{catalog.extension()}, and the handler's
//! // resources/list and resources/read go through catalog.resources and
//! // catalog.readResource.
//! ```

const std = @import("std");
const json = std.json;
const Io = std.Io;
const Allocator = std.mem.Allocator;
const Stringify = json.Stringify;

const mcp = @import("mcp");
const schema = mcp.schema;
const skills = mcp.skills;
const Request = mcp.Request;

const log = std.log.scoped(.fastmcp_skills);

/// One file of a skill handed to `Catalog.add`.
pub const File = struct {
    /// Path relative to the skill root, `/`-separated (`SKILL.md`,
    /// `references/FORMS.md`).
    path: []const u8,
    /// The raw bytes.
    content: []const u8,
    /// Defaults to a type guessed from the extension and content.
    mime_type: ?[]const u8 = null,
};

/// A skill handed to `Catalog.add`.
pub const Source = struct {
    /// `/`-separated skill path; its last segment must be the frontmatter
    /// `name` (`git-workflow`, `acme/billing/refunds`).
    path: []const u8,
    files: []const File,
    /// Whether `skills/list` and `resources/list` enumerate the skill. An
    /// unlisted skill is still served by URI and by `skills/get`.
    listed: bool = true,
};

pub const AddError = error{
    /// A path segment is empty, `.` or `..`, or the path is absolute.
    InvalidPath,
    /// The last segment of the skill path breaks the naming rules.
    InvalidName,
    /// The skill has no `SKILL.md` at its root.
    MissingSkillFile,
    /// The `SKILL.md` frontmatter is missing or cannot be read.
    InvalidFrontmatter,
    /// The frontmatter has no non-empty `name` or `description` string.
    MissingName,
    MissingDescription,
    /// The frontmatter `name` differs from the last skill path segment.
    NameMismatch,
    /// The source lists the same file twice.
    DuplicatePath,
    /// A skill with this path is already registered.
    DuplicateSkill,
    /// A file would replace a different file at the same URI, or a file and
    /// a directory would share a URI.
    ConflictingFile,
} || Allocator.Error;

/// What a resource says of itself when it is a file of a skill
/// (`Component.skill`). A transform that changes what reading it gives must
/// clear this.
pub const SkillFile = struct {
    /// `sha256:` and the hash of the content, in hex.
    digest: []const u8,
    size: u64,
    /// On the `SKILL.md`: the whole skill.
    skill: ?Manifest = null,

    pub const Manifest = struct {
        /// As JSON.
        frontmatter: []const u8,
        /// The `SKILL.md` first.
        files: []const Part,
    };

    pub const Part = struct {
        /// From the skill's directory, as in the file's URI.
        path: []const u8,
        digest: []const u8,
        size: u64,
    };
};

/// Skills held in memory, answering the extension's methods and serving
/// their files as resources. Set it up (`add`, `addDir`) before serving;
/// afterwards it is only read and may be shared by concurrent requests.
///
/// Everything it serves is owned by the catalog; results borrow it and
/// `req.arena`, and are valid until the response is written (or `deinit`).
pub const Catalog = struct {
    gpa: Allocator,
    /// Owns every string and file the catalog serves.
    arena: std.heap.ArenaAllocator,
    skills: std.ArrayList(Registered) = .empty,
    /// Every file, by URI.
    files: std.StringArrayHashMapUnmanaged(StoredFile) = .empty,
    /// Every directory above a file (skill roots, their subdirectories and
    /// skill path prefixes), by URI.
    dirs: std.StringArrayHashMapUnmanaged(Dir) = .empty,
    options: Options,

    pub const Options = struct {
        /// Caching hints for `skills/list` and `skills/get`.
        ttl_ms: u64 = 0,
        cache_scope: schema.CacheScope = .private,
        /// Entries per `skills/list` page; 0 lists everything at once.
        page_size: usize = 0,
        /// Answer `resources/directory/read` (and advertise `directoryRead`).
        directory_read: bool = true,
    };

    /// The `Options.extensions` entry for this catalog: advertises the
    /// extension (with `directoryRead` when `Options.directory_read`) and
    /// routes its methods here, through `mcp.skills.extension`'s checks.
    /// The catalog must outlive the server and not move.
    pub fn extension(self: *const Catalog) mcp.Extension {
        return if (self.options.directory_read)
            skills.extension(self, .{ .directory_read = true })
        else
            skills.extension(self, .{});
    }

    const Registered = struct {
        path: []const u8,
        /// `skill://<skill-path>`
        root: []const u8,
        /// `<root>/SKILL.md`
        uri: []const u8,
        name: []const u8,
        description: []const u8,
        /// The frontmatter rendered as JSON.
        frontmatter: []const u8,
        listed: bool,
    };

    const StoredFile = struct {
        uri: []const u8,
        /// The last path segment, unencoded.
        name: []const u8,
        content: []const u8,
        mime_type: []const u8,
        digest: [7 + 64]u8,
        /// Served as `text` (valid UTF-8 of a textual type) or as `blob`.
        text: bool,
    };

    const Dir = struct {
        /// The last path segment, unencoded.
        name: []const u8,
    };

    pub fn init(gpa: Allocator, options: Options) Catalog {
        return .{ .gpa = gpa, .arena = .init(gpa), .options = options };
    }

    pub fn deinit(self: *Catalog) void {
        self.skills.deinit(self.gpa);
        self.files.deinit(self.gpa);
        self.dirs.deinit(self.gpa);
        self.arena.deinit();
    }

    /// A catalog holding the same skills, to add more to for one request
    /// (`Catalog.copy(req.arena)` for a catalog that changes per request).
    /// What the copy serves from `self` is borrowed, so `self` must outlive
    /// it and not change while it lives; what is added to the copy is its
    /// own. Its options can be changed before use.
    pub fn copy(self: *const Catalog, gpa: Allocator) Allocator.Error!Catalog {
        var skills_list = try self.skills.clone(gpa);
        errdefer skills_list.deinit(gpa);
        var files_map = try self.files.clone(gpa);
        errdefer files_map.deinit(gpa);
        const dirs_map = try self.dirs.clone(gpa);
        return .{ .gpa = gpa, .arena = .init(gpa), .skills = skills_list, .files = files_map, .dirs = dirs_map, .options = self.options };
    }

    /// Registers a skill, copying `source`. On error nothing is registered
    /// (memory already taken from the catalog's arena is kept until
    /// `deinit`). Skills over the size limits are accepted with a warning.
    pub fn add(self: *Catalog, source: Source) AddError!void {
        try checkPath(source.path);
        const a = self.arena.allocator();
        const name_segment = lastSegment(source.path);
        if (!skills.validName(name_segment)) return error.InvalidName;

        var root_buf: std.ArrayList(u8) = .empty;
        try root_buf.appendSlice(a, skills.scheme);
        try appendEncodedPath(a, &root_buf, source.path, true);
        const root = root_buf.items;
        const uri = try std.mem.concat(a, u8, &.{ root, "/" ++ skills.skill_file });
        for (self.skills.items) |s| if (std.mem.eql(u8, s.uri, uri)) return error.DuplicateSkill;

        // Validate and render every file before touching the catalog.
        var new_files: std.ArrayList(StoredFile) = .empty;
        defer new_files.deinit(self.gpa);
        var skill_md: ?[]const u8 = null;
        var total: u64 = 0;
        for (source.files, 0..) |f, i| {
            try checkPath(f.path);
            for (source.files[0..i]) |g| if (std.mem.eql(u8, f.path, g.path)) return error.DuplicatePath;
            if (std.mem.eql(u8, f.path, skills.skill_file)) skill_md = f.content;
            var file_uri: std.ArrayList(u8) = .empty;
            try file_uri.appendSlice(a, root);
            try file_uri.append(a, '/');
            try appendEncodedPath(a, &file_uri, f.path, false);
            const content = try a.dupe(u8, f.content);
            const mime = if (f.mime_type) |m| try a.dupe(u8, m) else guessMimeType(f.path, f.content);
            try new_files.append(self.gpa, .{
                .uri = file_uri.items,
                .name = try a.dupe(u8, lastSegment(f.path)),
                .content = content,
                .mime_type = mime,
                .digest = skills.digestOf(content),
                .text = std.unicode.utf8ValidateSlice(content) and isTextual(mime),
            });
            total += f.content.len;
        }
        const md = skill_md orelse return error.MissingSkillFile;
        const fm = skills.frontmatter.parse(a, md) catch |err| switch (err) {
            error.OutOfMemory => |e| return e,
            else => return error.InvalidFrontmatter,
        };
        const name = stringField(fm, "name") orelse return error.MissingName;
        const description = stringField(fm, "description") orelse return error.MissingDescription;
        if (name.len == 0) return error.MissingName;
        if (description.len == 0) return error.MissingDescription;
        if (!std.mem.eql(u8, name, name_segment)) return error.NameMismatch;
        const rendered = try Stringify.valueAlloc(a, json.Value{ .object = fm }, .{});

        if (source.files.len > skills.max_resources or total > skills.max_total_size)
            log.warn("skill {s} has {d} files and {d} bytes; hosts need not accept more than {d} files or {d} bytes", .{ uri, source.files.len, total, skills.max_resources, skills.max_total_size });

        // Conflicts with what is registered: the same URI with other bytes,
        // or a file where a directory is (or the other way round).
        var new_dirs: std.ArrayList(Dir) = .empty;
        defer new_dirs.deinit(self.gpa);
        var new_dir_uris: std.ArrayList([]const u8) = .empty;
        defer new_dir_uris.deinit(self.gpa);
        var fresh: usize = 0;
        for (new_files.items) |f| {
            if (self.files.get(f.uri)) |existing| {
                if (!std.mem.eql(u8, existing.content, f.content)) return error.ConflictingFile;
            } else fresh += 1;
            if (self.dirs.contains(f.uri)) return error.ConflictingFile;
            var parent = f.uri;
            while (skills.parentOf(parent)) |p| : (parent = p) {
                if (self.files.contains(p)) return error.ConflictingFile;
                for (new_files.items) |g| if (std.mem.eql(u8, g.uri, p)) return error.ConflictingFile;
                if (self.dirs.contains(p)) continue;
                const seen = for (new_dir_uris.items) |d| {
                    if (std.mem.eql(u8, d, p)) break true;
                } else false;
                if (seen) continue;
                try new_dir_uris.append(self.gpa, p);
                try new_dirs.append(self.gpa, .{ .name = try percentDecode(a, lastSegment(p[skills.scheme.len..])) });
            }
        }

        try self.skills.ensureUnusedCapacity(self.gpa, 1);
        try self.files.ensureUnusedCapacity(self.gpa, fresh);
        try self.dirs.ensureUnusedCapacity(self.gpa, new_dirs.items.len);
        for (new_files.items) |f| {
            if (!self.files.contains(f.uri)) self.files.putAssumeCapacity(f.uri, f);
        }
        for (new_dir_uris.items, new_dirs.items) |u, d| self.dirs.putAssumeCapacity(u, d);
        self.skills.appendAssumeCapacity(.{
            .path = try a.dupe(u8, source.path),
            .root = root,
            .uri = uri,
            .name = name,
            .description = description,
            .frontmatter = rendered,
            .listed = source.listed,
        });
    }

    pub const AddDirError = AddError || Io.Dir.OpenError || Io.Dir.ReadFileAllocError || error{ SystemResources, Unexpected };

    /// Registers the skill in directory `sub_path` of `dir` at skill path
    /// `path` (`git-workflow`, `acme/billing/refunds`). Every regular file
    /// below it is a file of the skill; symbolic links, other special files
    /// and names starting with `.` are skipped.
    pub fn addDir(self: *Catalog, io: Io, dir: Io.Dir, sub_path: []const u8, path: []const u8, listed: bool) AddDirError!void {
        var scratch: std.heap.ArenaAllocator = .init(self.gpa);
        defer scratch.deinit();
        const s = scratch.allocator();
        var root = try dir.openDir(io, sub_path, .{ .iterate = true });
        defer root.close(io);
        var walker = try root.walk(self.gpa);
        defer walker.deinit();
        var files: std.ArrayList(File) = .empty;
        while (walker.next(io) catch |err| return mapWalkError(err)) |found| {
            if (found.kind != .file) continue;
            const rel = try s.dupe(u8, found.path);
            std.mem.replaceScalar(u8, rel, '\\', '/');
            var hidden = false;
            var segments = std.mem.splitScalar(u8, rel, '/');
            while (segments.next()) |seg| if (seg.len > 0 and seg[0] == '.') {
                hidden = true;
            };
            if (hidden) continue;
            const content = try found.dir.readFileAlloc(io, found.basename, s, .unlimited);
            try files.append(s, .{ .path = rel, .content = content });
        }
        // A stable order for listings, whatever order the directory gave.
        std.mem.sort(File, files.items, {}, struct {
            fn less(_: void, x: File, y: File) bool {
                const x_md = std.mem.eql(u8, x.path, skills.skill_file);
                const y_md = std.mem.eql(u8, y.path, skills.skill_file);
                if (x_md != y_md) return x_md;
                return std.mem.lessThan(u8, x.path, y.path);
            }
        }.less);
        return self.add(.{ .path = path, .files = files.items, .listed = listed });
    }

    /// Registers every skill below directory `sub_path` of `dir`: each
    /// directory holding a `SKILL.md` is a skill at its path relative to
    /// `sub_path` (`deploy`, `acme/billing/refunds`), listed. Directories
    /// starting with `.` are skipped. Returns how many skills were added;
    /// on error the ones added before it stay registered.
    pub fn addRoot(self: *Catalog, io: Io, dir: Io.Dir, sub_path: []const u8) AddDirError!usize {
        var scratch: std.heap.ArenaAllocator = .init(self.gpa);
        defer scratch.deinit();
        const s = scratch.allocator();
        var root = try dir.openDir(io, sub_path, .{ .iterate = true });
        defer root.close(io);
        var walker = try root.walk(self.gpa);
        defer walker.deinit();
        var found_paths: std.ArrayList([]const u8) = .empty;
        while (walker.next(io) catch |err| return mapWalkError(err)) |found| {
            if (found.kind != .file or !std.mem.eql(u8, found.basename, skills.skill_file)) continue;
            const rel = try s.dupe(u8, found.path);
            std.mem.replaceScalar(u8, rel, '\\', '/');
            const slash = std.mem.lastIndexOfScalar(u8, rel, '/') orelse continue; // a SKILL.md at the root names no skill
            const path = rel[0..slash];
            var hidden = false;
            var segments = std.mem.splitScalar(u8, path, '/');
            while (segments.next()) |seg| if (seg.len > 0 and seg[0] == '.') {
                hidden = true;
            };
            if (!hidden) try found_paths.append(s, path);
        }
        std.mem.sort([]const u8, found_paths.items, {}, struct {
            fn less(_: void, x: []const u8, y: []const u8) bool {
                return std.mem.lessThan(u8, x, y);
            }
        }.less);
        for (found_paths.items) |path| try self.addDir(io, root, path, path, true);
        return found_paths.items.len;
    }

    fn mapWalkError(err: anyerror) AddDirError {
        return switch (err) {
            error.OutOfMemory => error.OutOfMemory,
            error.SystemResources => error.SystemResources,
            else => error.Unexpected,
        };
    }

    // -- answering requests ------------------------------------------------

    /// The skill whose `SKILL.md` is `uri`.
    fn find(self: *const Catalog, uri: []const u8) ?*const Registered {
        for (self.skills.items) |*s| if (std.mem.eql(u8, s.uri, uri)) return s;
        return null;
    }

    /// The entry of `skill`, allocated in `arena`: every file under its root,
    /// nested skills' files included.
    fn entry(self: *const Catalog, arena: Allocator, skill: *const Registered) Allocator.Error!skills.Entry {
        var digests: std.ArrayList(skills.FileDigest) = .empty;
        const own = self.files.getPtr(skill.uri).?;
        try digests.append(arena, .{ .uri = own.uri, .digest = &own.digest, .size = own.content.len });
        for (self.files.values()) |*f| {
            if (std.mem.eql(u8, f.uri, own.uri)) continue;
            if (!skills.under(f.uri, skill.root)) continue;
            try digests.append(arena, .{ .uri = f.uri, .digest = &f.digest, .size = f.content.len });
        }
        return .{ .uri = skill.uri, .frontmatter = .{ .raw = skill.frontmatter }, .resources = .{ .files = digests.items } };
    }

    /// `skills/list`: the listed skills, `Options.page_size` at a time.
    pub fn listSkills(self: *const Catalog, req: *Request, params: schema.ListParams) !skills.ListSkillsResult {
        var start: usize = 0;
        if (params.cursor) |c| start = std.fmt.parseInt(usize, c, 10) catch return req.reject(.invalid_params, "Invalid cursor");
        var listed: std.ArrayList(*const Registered) = .empty;
        for (self.skills.items) |*s| if (s.listed) try listed.append(req.arena, s);
        if (start > listed.items.len) return req.reject(.invalid_params, "Invalid cursor");
        const end = if (self.options.page_size == 0) listed.items.len else @min(listed.items.len, start + self.options.page_size);
        const entries = try req.arena.alloc(skills.Entry, end - start);
        for (listed.items[start..end], entries) |s, *e| e.* = try self.entry(req.arena, s);
        return .{
            .skills = entries,
            .nextCursor = if (end < listed.items.len) try std.fmt.allocPrint(req.arena, "{d}", .{end}) else null,
            .ttlMs = self.options.ttl_ms,
            .cacheScope = self.options.cache_scope,
        };
    }

    /// `skills/get`: the entry of any skill served, listed or not; `-32602`
    /// for anything else.
    pub fn getSkill(self: *const Catalog, req: *Request, params: skills.GetSkillParams) !skills.GetSkillResult {
        const skill = self.find(params.uri) orelse {
            const data = try Stringify.valueAlloc(req.arena, .{ .uri = params.uri }, .{});
            return req.rejectWithData(.invalid_params, "Unknown skill", .{ .raw = data });
        };
        return .{ .skill = try self.entry(req.arena, skill), .ttlMs = self.options.ttl_ms, .cacheScope = self.options.cache_scope };
    }

    /// The resource metadata of every file of a listed skill, allocated in
    /// `arena`, for a handler that merges them into its own `resources/list`.
    /// A `SKILL.md` is named and described from its frontmatter.
    pub fn resources(self: *const Catalog, arena: Allocator) Allocator.Error![]schema.Resource {
        var out: std.ArrayList(schema.Resource) = .empty;
        for (self.files.values()) |*f| {
            const visible = for (self.skills.items) |*s| {
                if (s.listed and (std.mem.eql(u8, f.uri, s.uri) or skills.under(f.uri, s.root))) break true;
            } else false;
            if (visible) try out.append(arena, self.resourceOf(f));
        }
        return out.items;
    }

    fn resourceOf(self: *const Catalog, f: *const StoredFile) schema.Resource {
        if (self.find(f.uri)) |s| return .{
            .uri = f.uri,
            .name = s.name,
            .description = s.description,
            .mimeType = f.mime_type,
            .size = f.content.len,
        };
        return .{ .uri = f.uri, .name = f.name, .mimeType = f.mime_type, .size = f.content.len };
    }

    /// What the resource at `uri` says of itself, or null when it is not one
    /// of these files.
    pub fn file(self: *const Catalog, arena: Allocator, uri: []const u8) Allocator.Error!?struct { info: schema.Resource, skill: SkillFile } {
        const f = self.files.getPtr(uri) orelse return null;
        var skill: SkillFile = .{ .digest = &f.digest, .size = f.content.len };
        if (self.find(uri)) |s| {
            const files = (try self.entry(arena, s)).resources.files;
            const parts = try arena.alloc(SkillFile.Part, files.len);
            for (files, parts) |from, *to| to.* = .{ .path = from.uri[s.root.len + 1 ..], .digest = from.digest, .size = from.size };
            skill.skill = .{ .frontmatter = s.frontmatter, .files = parts };
        }
        return .{ .info = self.resourceOf(f), .skill = skill };
    }

    /// `resources/list` for a handler that serves nothing but skills: every
    /// file of every listed skill, in one page.
    pub fn listResources(self: *const Catalog, req: *Request, params: schema.ListParams) !schema.ListResourcesResult {
        if (params.cursor != null) return req.reject(.invalid_params, "Invalid cursor");
        return .{ .resources = try self.resources(req.arena) };
    }

    /// `resources/read` of a skill file, or `null` when `uri` is not one
    /// (so the handler can serve its own resources or answer not found).
    pub fn readResource(self: *const Catalog, arena: Allocator, uri: []const u8) Allocator.Error!?schema.ReadResourceResult {
        const f = self.files.getPtr(uri) orelse return null;
        const contents: schema.ResourceContents = if (f.text)
            .{ .text = .{ .uri = f.uri, .mimeType = f.mime_type, .text = f.content } }
        else blob: {
            const encoder = std.base64.standard.Encoder;
            const buf = try arena.alloc(u8, encoder.calcSize(f.content.len));
            break :blob .{ .blob = .{ .uri = f.uri, .mimeType = f.mime_type, .blob = encoder.encode(buf, f.content) } };
        };
        return .{ .contents = try arena.dupe(schema.ResourceContents, &.{contents}) };
    }

    /// `resources/directory/read`: the direct children of a directory, in
    /// one page. Anything that is not a directory is `-32602`.
    pub fn readDirectory(self: *const Catalog, req: *Request, params: skills.ReadDirectoryParams) !skills.ReadDirectoryResult {
        if (!self.dirs.contains(params.uri)) {
            const data = try Stringify.valueAlloc(req.arena, .{ .uri = params.uri }, .{});
            const message = if (self.files.contains(params.uri)) "Not a directory" else "Resource not found";
            return req.rejectWithData(.invalid_params, message, .{ .raw = data });
        }
        if (params.cursor != null) return req.reject(.invalid_params, "Invalid cursor");
        var children: std.ArrayList(schema.Resource) = .empty;
        for (self.files.values()) |*f| if (skills.isChild(f.uri, params.uri)) try children.append(req.arena, self.resourceOf(f));
        for (self.dirs.keys(), self.dirs.values()) |u, d| if (skills.isChild(u, params.uri))
            try children.append(req.arena, .{ .uri = u, .name = d.name, .mimeType = skills.directory_mime_type });
        return .{ .resources = children.items };
    }
};

fn stringField(o: json.ObjectMap, name: []const u8) ?[]const u8 {
    return switch (o.get(name) orelse return null) {
        .string => |s| s,
        else => null,
    };
}

fn lastSegment(path: []const u8) []const u8 {
    const slash = std.mem.lastIndexOfScalar(u8, path, '/') orelse return path;
    return path[slash + 1 ..];
}

fn checkPath(path: []const u8) AddError!void {
    if (path.len == 0) return error.InvalidPath;
    var it = std.mem.splitScalar(u8, path, '/');
    while (it.next()) |seg| {
        if (seg.len == 0 or std.mem.eql(u8, seg, ".") or std.mem.eql(u8, seg, "..")) return error.InvalidPath;
        for (seg) |c| if (c < 0x20 or c == 0x7f) return error.InvalidPath;
    }
}

/// Appends `path` with every byte that is not a URI path character
/// percent-encoded. In the first segment of a skill path (the URI
/// authority), `:` and `@` are encoded too.
fn appendEncodedPath(a: Allocator, out: *std.ArrayList(u8), path: []const u8, authority_first: bool) Allocator.Error!void {
    var first = authority_first;
    for (path) |c| {
        if (c == '/') {
            first = false;
            try out.append(a, '/');
            continue;
        }
        const plain = switch (c) {
            'a'...'z', 'A'...'Z', '0'...'9', '-', '.', '_', '~', '!', '$', '&', '\'', '(', ')', '*', '+', ',', ';', '=' => true,
            ':', '@' => !first,
            else => false,
        };
        if (plain) {
            try out.append(a, c);
        } else {
            const hex = "0123456789ABCDEF";
            try out.appendSlice(a, &.{ '%', hex[c >> 4], hex[c & 15] });
        }
    }
}

pub fn percentDecode(a: Allocator, s: []const u8) Allocator.Error![]const u8 {
    if (std.mem.indexOfScalar(u8, s, '%') == null) return s;
    const out = try a.alloc(u8, s.len);
    var w: usize = 0;
    var r: usize = 0;
    while (r < s.len) : (r += 1) {
        if (s[r] == '%' and r + 2 < s.len) {
            if (std.fmt.parseInt(u8, s[r + 1 .. r + 3], 16)) |b| {
                out[w] = b;
                w += 1;
                r += 2;
                continue;
            } else |_| {}
        }
        out[w] = s[r];
        w += 1;
    }
    return out[0..w];
}

/// A media type for a skill file from its extension, falling back on
/// whether the content is text.
pub fn guessMimeType(path: []const u8, content: []const u8) []const u8 {
    const table = [_]struct { []const u8, []const u8 }{
        .{ ".md", "text/markdown" },
        .{ ".markdown", "text/markdown" },
        .{ ".txt", "text/plain" },
        .{ ".py", "text/x-python" },
        .{ ".sh", "text/x-shellscript" },
        .{ ".js", "text/javascript" },
        .{ ".mjs", "text/javascript" },
        .{ ".ts", "text/x-typescript" },
        .{ ".html", "text/html" },
        .{ ".css", "text/css" },
        .{ ".csv", "text/csv" },
        .{ ".json", "application/json" },
        .{ ".yaml", "application/yaml" },
        .{ ".yml", "application/yaml" },
        .{ ".toml", "application/toml" },
        .{ ".xml", "application/xml" },
        .{ ".zig", "text/x-zig" },
        .{ ".png", "image/png" },
        .{ ".jpg", "image/jpeg" },
        .{ ".jpeg", "image/jpeg" },
        .{ ".gif", "image/gif" },
        .{ ".svg", "image/svg+xml" },
        .{ ".pdf", "application/pdf" },
    };
    for (table) |t| if (std.ascii.endsWithIgnoreCase(path, t[0])) return t[1];
    return if (std.unicode.utf8ValidateSlice(content)) "text/plain" else "application/octet-stream";
}

fn isTextual(mime: []const u8) bool {
    if (std.mem.startsWith(u8, mime, "text/")) return true;
    const textual = [_][]const u8{ "application/json", "application/yaml", "application/toml", "application/xml", "application/javascript", "image/svg+xml" };
    for (textual) |t| if (std.mem.eql(u8, mime, t)) return true;
    return std.mem.endsWith(u8, mime, "+json") or std.mem.endsWith(u8, mime, "+xml");
}
