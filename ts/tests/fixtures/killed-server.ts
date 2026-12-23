// Dies by signal without being asked to, as when the kernel runs out of memory.
process.kill(process.pid, 'SIGKILL')
