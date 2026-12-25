// Dies by signal: SIGKILL is what the kernel sends when it runs out of memory.
process.kill(process.pid, process.env['DIE_BY'] ?? 'SIGKILL')
