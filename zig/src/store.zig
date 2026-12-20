//! A key-value store: where fastmcp keeps what should outlive a request,
//! such as cached responses. It is py-key-value's interface, which python
//! FastMCP uses, with writes that depend on whether the key is there.

const std = @import("std");
const Io = std.Io;
const Allocator = std.mem.Allocator;
const eql = std.mem.eql;

/// JSON objects under a collection and a key, each for as long as it was
/// given. Type-erased, like `std.mem.Allocator`: make one with
/// `Store.of(&backend)`, where the backend's type has
///
/// - `get(self, io, arena, collection, key) Store.Error!?[]const u8`
/// - `put(self, io, collection, key, value, Store.Put) Store.Error!bool`
/// - `delete(self, io, collection, key) Store.Error!bool`
///
/// and may be used from several threads. `fastmcp.testing.checkStore` checks
/// that one behaves as described here. `Memory` is the one for a single
/// process.
pub const Store = struct {
    ptr: *anyopaque,
    vtable: *const VTable,

    pub const Error = Allocator.Error || Io.Cancelable || error{
        /// The value is not one JSON object.
        NotAnObject,
        /// The time to live is zero or negative. A lifetime worked out from
        /// a deadline that has passed must not become one without end.
        InvalidTtl,
        /// The backend could not be reached, or what it holds not read.
        StoreFailed,
    };

    pub const Put = struct {
        /// Null keeps the value until it is deleted.
        ttl: ?Io.Duration = null,
        when: enum {
            always,
            /// Only when there is no live value. Of several callers at once,
            /// one is told that it stored its value.
            absent,
            /// Only over a live value, so that a write racing with a
            /// deletion does not bring the value back.
            present,
        } = .always,
    };

    const VTable = struct {
        get: *const fn (*anyopaque, Io, Allocator, []const u8, []const u8) Error!?[]const u8,
        put: *const fn (*anyopaque, Io, []const u8, []const u8, []const u8, Put) Error!bool,
        delete: *const fn (*anyopaque, Io, []const u8, []const u8) Error!bool,
    };

    pub fn of(ptr: anytype) Store {
        const P = @TypeOf(ptr);
        const Calls = struct {
            fn get(p: *anyopaque, io: Io, arena: Allocator, collection: []const u8, key: []const u8) Error!?[]const u8 {
                return @as(P, @ptrCast(@alignCast(p))).get(io, arena, collection, key);
            }
            fn put(p: *anyopaque, io: Io, collection: []const u8, key: []const u8, value: []const u8, options: Put) Error!bool {
                return @as(P, @ptrCast(@alignCast(p))).put(io, collection, key, value, options);
            }
            fn delete(p: *anyopaque, io: Io, collection: []const u8, key: []const u8) Error!bool {
                return @as(P, @ptrCast(@alignCast(p))).delete(io, collection, key);
            }
        };
        return .{ .ptr = @ptrCast(@constCast(ptr)), .vtable = &.{ .get = Calls.get, .put = Calls.put, .delete = Calls.delete } };
    }

    /// The live value, as JSON text in `arena`, or null.
    pub fn get(s: Store, io: Io, arena: Allocator, collection: []const u8, key: []const u8) Error!?[]const u8 {
        return s.vtable.get(s.ptr, io, arena, collection, key);
    }

    /// Stores `value`, the text of a JSON object, over whatever is there.
    /// Returns whether it did, which depends on `options.when`.
    pub fn put(s: Store, io: Io, collection: []const u8, key: []const u8, value: []const u8, options: Put) Error!bool {
        if (options.ttl) |ttl| if (ttl.toNanoseconds() <= 0) return error.InvalidTtl;
        if (!isObject(value)) return error.NotAnObject;
        return s.vtable.put(s.ptr, io, collection, key, value, options);
    }

    /// Returns whether this call removed a live value. Of several callers at
    /// once, one is told so, and may treat the value as used up.
    pub fn delete(s: Store, io: Io, collection: []const u8, key: []const u8) Error!bool {
        return s.vtable.delete(s.ptr, io, collection, key);
    }

    fn isObject(text: []const u8) bool {
        const start = std.mem.trimStart(u8, text, " \t\r\n");
        if (start.len == 0 or start[0] != '{') return false;
        // Holds one bit for each level of nesting.
        var buffer: [1024]u8 = undefined;
        var fixed: std.heap.FixedBufferAllocator = .init(&buffer);
        return std.json.validate(fixed.allocator(), text) catch false;
    }
};

/// A store in this process's memory, gone when it exits.
pub const Memory = struct {
    gpa: Allocator,
    /// With this many values, a new one takes the place of the one written
    /// longest ago. Null is no limit.
    max_entries: ?usize = null,

    mutex: Io.Mutex = .init,
    entries: std.HashMapUnmanaged(Name, *Entry, NameContext, 80) = .empty,
    /// The one written longest ago first.
    order: std.DoublyLinkedList = .{},
    /// The size at which the next new value has the expired ones removed.
    sweep_at: usize = 64,

    const Name = struct { collection: []const u8, key: []const u8 };
    const NameContext = struct {
        pub fn hash(_: NameContext, name: Name) u64 {
            var h: std.hash.Wyhash = .init(name.collection.len);
            h.update(name.collection);
            h.update(name.key);
            return h.final();
        }
        pub fn eql(_: NameContext, a: Name, b: Name) bool {
            return std.mem.eql(u8, a.collection, b.collection) and std.mem.eql(u8, a.key, b.key);
        }
    };
    const Entry = struct {
        node: std.DoublyLinkedList.Node = .{},
        name: Name,
        value: []const u8,
        expires: ?Io.Timestamp,

        fn live(e: *const Entry, now: Io.Timestamp) bool {
            const expires = e.expires orelse return true;
            return now.toNanoseconds() < expires.toNanoseconds();
        }
    };

    pub fn deinit(m: *Memory) void {
        while (m.order.first) |node| m.drop(entryOf(node));
        m.entries.deinit(m.gpa);
        m.* = undefined;
    }

    pub fn store(m: *Memory) Store {
        return .of(m);
    }

    pub fn get(m: *Memory, io: Io, arena: Allocator, collection: []const u8, key: []const u8) Store.Error!?[]const u8 {
        try m.mutex.lock(io);
        defer m.mutex.unlock(io);
        const entry = m.find(io, .{ .collection = collection, .key = key }) orelse return null;
        return try arena.dupe(u8, entry.value);
    }

    pub fn put(m: *Memory, io: Io, collection: []const u8, key: []const u8, value: []const u8, options: Store.Put) Store.Error!bool {
        const name: Name = .{ .collection = collection, .key = key };
        const entry = try m.make(name, value);
        errdefer m.free(entry);
        try m.mutex.lock(io);
        defer m.mutex.unlock(io);
        const old = m.find(io, name);
        const wanted = switch (options.when) {
            .always => true,
            .absent => old == null,
            .present => old != null,
        };
        if (!wanted) {
            m.free(entry);
            return false;
        }
        try m.entries.ensureUnusedCapacity(m.gpa, 1);
        if (old) |e| m.drop(e) else m.makeRoom(io);
        const now = Io.Timestamp.now(io, .boot);
        if (options.ttl) |ttl| entry.expires = now.addDuration(ttl);
        m.entries.putAssumeCapacityNoClobber(entry.name, entry);
        m.order.append(&entry.node);
        return true;
    }

    pub fn delete(m: *Memory, io: Io, collection: []const u8, key: []const u8) Store.Error!bool {
        try m.mutex.lock(io);
        defer m.mutex.unlock(io);
        m.drop(m.find(io, .{ .collection = collection, .key = key }) orelse return false);
        return true;
    }

    /// The live entry under `name`. One that has expired is dropped.
    fn find(m: *Memory, io: Io, name: Name) ?*Entry {
        const entry = m.entries.get(name) orelse return null;
        if (entry.live(Io.Timestamp.now(io, .boot))) return entry;
        m.drop(entry);
        return null;
    }

    fn makeRoom(m: *Memory, io: Io) void {
        const full = if (m.max_entries) |most| m.entries.count() >= most else false;
        if (full or m.entries.count() >= m.sweep_at) {
            const now = Io.Timestamp.now(io, .boot);
            var next = m.order.first;
            // A full store is swept only as often as one that still grows:
            // a sweep on every write would cost as much as the store is big.
            if (m.entries.count() >= m.sweep_at) while (next) |node| {
                next = node.next;
                if (!entryOf(node).live(now)) m.drop(entryOf(node));
            };
            m.sweep_at = @max(64, 2 * m.entries.count());
        }
        if (m.max_entries) |most| while (m.entries.count() >= most) {
            m.drop(entryOf(m.order.first orelse break));
        };
    }

    fn make(m: *Memory, name: Name, value: []const u8) Allocator.Error!*Entry {
        const entry = try m.gpa.create(Entry);
        errdefer m.gpa.destroy(entry);
        const collection = try m.gpa.dupe(u8, name.collection);
        errdefer m.gpa.free(collection);
        const key = try m.gpa.dupe(u8, name.key);
        errdefer m.gpa.free(key);
        entry.* = .{ .name = .{ .collection = collection, .key = key }, .value = try m.gpa.dupe(u8, value), .expires = null };
        return entry;
    }

    fn drop(m: *Memory, entry: *Entry) void {
        _ = m.entries.remove(entry.name);
        m.order.remove(&entry.node);
        m.free(entry);
    }

    fn free(m: *Memory, entry: *Entry) void {
        m.gpa.free(entry.name.collection);
        m.gpa.free(entry.name.key);
        m.gpa.free(entry.value);
        m.gpa.destroy(entry);
    }

    fn entryOf(node: *std.DoublyLinkedList.Node) *Entry {
        return @alignCast(@as(*align(@alignOf(std.DoublyLinkedList.Node)) Entry, @fieldParentPtr("node", node)));
    }
};

test "a store in memory" {
    const testing = std.testing;
    var memory: Memory = .{ .gpa = testing.allocator };
    defer memory.deinit();
    try @import("testing.zig").checkStore(testing.io, testing.allocator, memory.store());
}

test "a full store forgets what was written longest ago" {
    const testing = std.testing;
    const io = testing.io;
    var memory: Memory = .{ .gpa = testing.allocator, .max_entries = 3 };
    defer memory.deinit();
    const store = memory.store();
    for ([_][]const u8{ "a", "b", "c", "a", "d" }) |key| _ = try store.put(io, "x", key, "{}", .{});
    var arena: std.heap.ArenaAllocator = .init(testing.allocator);
    defer arena.deinit();
    for ([_][]const u8{ "a", "b", "c", "d" }, [_]bool{ true, false, true, true }) |key, there|
        try testing.expectEqual(there, try store.get(io, arena.allocator(), "x", key) != null);
}

test "values nobody asks for again do not pile up" {
    const testing = std.testing;
    const io = testing.io;
    var memory: Memory = .{ .gpa = testing.allocator };
    defer memory.deinit();
    var buffer: [8]u8 = undefined;
    for (0..64) |i| _ = try memory.store().put(io, "x", try std.fmt.bufPrint(&buffer, "{d}", .{i}), "{}", .{ .ttl = .fromMilliseconds(1) });
    try io.sleep(.fromMilliseconds(5), .awake);
    _ = try memory.store().put(io, "x", "last", "{}", .{});
    try testing.expectEqual(1, memory.entries.count());
}

test "running out of memory leaves a store as it was" {
    const testing = std.testing;
    try testing.checkAllAllocationFailures(testing.allocator, struct {
        fn run(gpa: Allocator) !void {
            var memory: Memory = .{ .gpa = gpa };
            defer memory.deinit();
            _ = try memory.store().put(testing.io, "x", "k", "{\"v\":1}", .{});
            errdefer {
                const entry = memory.entries.get(.{ .collection = "x", .key = "k" }).?;
                testing.expectEqualStrings("{\"v\":1}", entry.value) catch unreachable;
            }
            _ = try memory.store().put(testing.io, "x", "k", "{\"v\":2}", .{});
        }
    }.run, .{});
}
