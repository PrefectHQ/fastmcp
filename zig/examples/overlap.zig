//! For the examples' tests: the same call from several clients at once.
//! A server answers them at the same time, so a tool that changes the
//! server's state with neither a lock nor `.serial = true` loses some of it,
//! or crashes.

const std = @import("std");
const Io = std.Io;
const Allocator = std.mem.Allocator;

pub const callers = 8;

/// Runs `call(context, arena, caller)` for every caller at once, and fails
/// with the first error any of them had.
pub fn overlap(io: Io, context: anytype, comptime call: fn (@TypeOf(context), Allocator, usize) anyerror!void) !void {
    const Caller = struct {
        fn run(shared: @TypeOf(context), caller: usize) anyerror!void {
            var arena: std.heap.ArenaAllocator = .init(std.testing.allocator);
            defer arena.deinit();
            return call(shared, arena.allocator(), caller);
        }
    };
    var calling: [callers]Io.Future(anyerror!void) = undefined;
    var started: usize = 0;
    defer for (calling[0..started]) |*future| future.cancel(io) catch {};
    for (&calling, 0..) |*future, caller| {
        future.* = try io.concurrent(Caller.run, .{ context, caller });
        started += 1;
    }
    for (&calling) |*future| try future.await(io);
}

/// An allocator that pauses before each allocation, so that calls which can
/// meet inside a tool do.
pub const Pausing = struct {
    io: Io,
    child: Allocator,

    pub fn allocator(p: *Pausing) Allocator {
        return .{ .ptr = p, .vtable = &.{ .alloc = alloc, .resize = resize, .remap = remap, .free = free } };
    }

    fn alloc(ptr: *anyopaque, len: usize, alignment: std.mem.Alignment, ret_addr: usize) ?[*]u8 {
        const p: *Pausing = @ptrCast(@alignCast(ptr));
        p.io.sleep(.fromMicroseconds(200), .awake) catch return null;
        return p.child.rawAlloc(len, alignment, ret_addr);
    }

    fn resize(ptr: *anyopaque, memory: []u8, alignment: std.mem.Alignment, new_len: usize, ret_addr: usize) bool {
        const p: *Pausing = @ptrCast(@alignCast(ptr));
        return p.child.rawResize(memory, alignment, new_len, ret_addr);
    }

    fn remap(ptr: *anyopaque, memory: []u8, alignment: std.mem.Alignment, new_len: usize, ret_addr: usize) ?[*]u8 {
        const p: *Pausing = @ptrCast(@alignCast(ptr));
        return p.child.rawRemap(memory, alignment, new_len, ret_addr);
    }

    fn free(ptr: *anyopaque, memory: []u8, alignment: std.mem.Alignment, ret_addr: usize) void {
        const p: *Pausing = @ptrCast(@alignCast(ptr));
        p.child.rawFree(memory, alignment, ret_addr);
    }
};
