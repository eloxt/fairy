import Darwin
import Foundation
import os

/// Errors thrown when spawning or communicating with a Chromium process over FD 3/4 pipes.
public enum POSIXPipeProcessError: Error, Sendable, LocalizedError {
    case pipeCreationFailed(Int32)
    case spawnFailed(Int32)
    case processNotRunning
    case writeFailed(Int32)
    case readFailed(Int32)

    public var errorDescription: String? {
        switch self {
        case .pipeCreationFailed(let code):
            return "Failed to create browser IPC pipe (errno \(code))."
        case .spawnFailed(let code):
            return "Failed to launch browser engine (errno \(code))."
        case .processNotRunning:
            return "Browser engine process is not running."
        case .writeFailed(let code):
            return "Failed to write to browser IPC pipe (errno \(code))."
        case .readFailed(let code):
            return "Failed to read from browser IPC pipe (errno \(code))."
        }
    }
}

/// Manages a Chromium-family child process launched via `posix_spawn` with:
/// - Inherited FD 3 (`--remote-debugging-pipe` child read end, parent writes commands)
/// - Inherited FD 4 (`--remote-debugging-pipe` child write end, parent reads responses/events)
/// - Isolated process group (`POSIX_SPAWN_SETPGROUP`, `pgid == pid`) so `terminateProcessGroupSynchronously`
///   can reap the entire browser tree (`kill(-pid, SIGTERM)` -> grace -> `SIGKILL`) with zero orphan helpers.
/// - Zero open TCP localhost ports (no `--remote-debugging-port`).
public final class POSIXPipeProcess: @unchecked Sendable {
    private struct State {
        var pid: pid_t = 0
        var parentWriteFD: Int32 = -1 // Connected to child FD 3
        var parentReadFD: Int32 = -1  // Connected to child FD 4
        var terminated: Bool = false
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    public let executablePath: String
    public let arguments: [String]

    public init(executablePath: String, arguments: [String]) throws {
        self.executablePath = executablePath
        self.arguments = arguments

        var toChildPipe: [Int32] = [-1, -1]   // [0] = child reads (FD 3), [1] = parent writes
        var fromChildPipe: [Int32] = [-1, -1] // [0] = parent reads, [1] = child writes (FD 4)

        guard Darwin.pipe(&toChildPipe) == 0 else {
            throw POSIXPipeProcessError.pipeCreationFailed(errno)
        }
        guard Darwin.pipe(&fromChildPipe) == 0 else {
            let err = errno
            Darwin.close(toChildPipe[0])
            Darwin.close(toChildPipe[1])
            throw POSIXPipeProcessError.pipeCreationFailed(err)
        }

        // Prevent parent pipe ends from leaking into the child process.
        _ = fcntl(toChildPipe[1], F_SETFD, FD_CLOEXEC)
        _ = fcntl(fromChildPipe[0], F_SETFD, FD_CLOEXEC)
        // Prevent SIGPIPE crashes if the child exits while parent writes.
        var noSigPipe: Int32 = 1
        _ = fcntl(toChildPipe[1], F_SETNOSIGPIPE, &noSigPipe)

        var fileActions: posix_spawn_file_actions_t?
        posix_spawn_file_actions_init(&fileActions)
        defer { posix_spawn_file_actions_destroy(&fileActions) }

        // Map pipes safely to child FD 3 (read) and FD 4 (write), handling any FD collision.
        let childReadSrc = toChildPipe[0]
        let childWriteSrc = fromChildPipe[1]

        // Close parent ends in child explicitly as belt-and-suspenders alongside FD_CLOEXEC.
        posix_spawn_file_actions_addclose(&fileActions, toChildPipe[1])
        posix_spawn_file_actions_addclose(&fileActions, fromChildPipe[0])

        // Redirect child stdin/stdout/stderr to /dev/null so browser logs never block stdio pipes.
        posix_spawn_file_actions_addopen(&fileActions, STDIN_FILENO, "/dev/null", O_RDONLY, 0)
        posix_spawn_file_actions_addopen(&fileActions, STDOUT_FILENO, "/dev/null", O_WRONLY, 0)
        posix_spawn_file_actions_addopen(&fileActions, STDERR_FILENO, "/dev/null", O_WRONLY, 0)

        if childReadSrc == 4 && childWriteSrc == 3 {
            // Rare swap case: move FD 4 to a temporary high FD first.
            let tempFD: Int32 = 99
            posix_spawn_file_actions_adddup2(&fileActions, childReadSrc, tempFD)
            posix_spawn_file_actions_adddup2(&fileActions, childWriteSrc, 4)
            posix_spawn_file_actions_adddup2(&fileActions, tempFD, 3)
            posix_spawn_file_actions_addclose(&fileActions, tempFD)
        } else if childWriteSrc == 3 {
            posix_spawn_file_actions_adddup2(&fileActions, childWriteSrc, 4)
            posix_spawn_file_actions_adddup2(&fileActions, childReadSrc, 3)
            if childReadSrc != 3 && childReadSrc != 4 {
                posix_spawn_file_actions_addclose(&fileActions, childReadSrc)
            }
        } else {
            posix_spawn_file_actions_adddup2(&fileActions, childReadSrc, 3)
            posix_spawn_file_actions_adddup2(&fileActions, childWriteSrc, 4)
            if childReadSrc != 3 && childReadSrc != 4 {
                posix_spawn_file_actions_addclose(&fileActions, childReadSrc)
            }
            if childWriteSrc != 3 && childWriteSrc != 4 {
                posix_spawn_file_actions_addclose(&fileActions, childWriteSrc)
            }
        }

        var attr: posix_spawnattr_t?
        posix_spawnattr_init(&attr)
        defer { posix_spawnattr_destroy(&attr) }

        let flags: Int16 = Int16(POSIX_SPAWN_SETPGROUP)
        posix_spawnattr_setflags(&attr, flags)
        posix_spawnattr_setpgroup(&attr, 0)

        let argvStrings = [executablePath] + arguments
        var cArgs: [UnsafeMutablePointer<CChar>?] = argvStrings.map { strdup($0) }
        cArgs.append(nil)
        defer {
            for ptr in cArgs {
                if let ptr { free(ptr) }
            }
        }

        var childPID: pid_t = 0
        let spawnStatus = posix_spawn(
            &childPID,
            executablePath,
            &fileActions,
            &attr,
            &cArgs,
            environ
        )

        // Parent closes child-side FDs unconditionally.
        Darwin.close(toChildPipe[0])
        Darwin.close(fromChildPipe[1])

        guard spawnStatus == 0, childPID > 0 else {
            Darwin.close(toChildPipe[1])
            Darwin.close(fromChildPipe[0])
            throw POSIXPipeProcessError.spawnFailed(spawnStatus)
        }

        let spawnedPID = childPID
        let parentWriteFD = toChildPipe[1]
        let parentReadFD = fromChildPipe[0]
        self.state.withLock { s in
            s.pid = spawnedPID
            s.parentWriteFD = parentWriteFD
            s.parentReadFD = parentReadFD
            s.terminated = false
        }
    }

    deinit {
        terminateProcessGroupSynchronously(gracePeriod: 0.1)
    }

    public var pid: pid_t {
        state.withLock { $0.pid }
    }

    public var isRunning: Bool {
        let currentPID = state.withLock { s -> pid_t in
            guard !s.terminated, s.pid > 0 else { return 0 }
            return s.pid
        }
        guard currentPID > 0 else { return false }
        var status: Int32 = 0
        let waited = waitpid(currentPID, &status, WNOHANG)
        if waited == currentPID {
            markTerminatedAndCloseFDs()
            return false
        }
        return kill(currentPID, 0) == 0
    }

    /// Writes all bytes to the child's FD 3 pipe synchronously.
    public func writeAll(_ data: Data) throws {
        let fd = state.withLock { s -> Int32 in
            guard !s.terminated else { return -1 }
            return s.parentWriteFD
        }
        guard fd >= 0 else {
            throw POSIXPipeProcessError.processNotRunning
        }

        try data.withUnsafeBytes { rawBuf in
            guard let base = rawBuf.baseAddress else { return }
            var offset = 0
            let total = rawBuf.count
            while offset < total {
                let written = Darwin.write(fd, base.advanced(by: offset), total - offset)
                if written > 0 {
                    offset += written
                } else if written < 0 {
                    let err = errno
                    if err == EINTR { continue }
                    throw POSIXPipeProcessError.writeFailed(err)
                } else {
                    throw POSIXPipeProcessError.writeFailed(EPIPE)
                }
            }
        }
    }

    /// Reads up to `maxBytes` from the child's FD 4 pipe. Returns empty `Data` on EOF.
    public func readChunk(maxBytes: Int = 65_536) throws -> Data {
        let fd = state.withLock { s -> Int32 in
            guard !s.terminated else { return -1 }
            return s.parentReadFD
        }
        guard fd >= 0 else {
            return Data()
        }

        var buffer = [UInt8](repeating: 0, count: max(1024, maxBytes))
        while true {
            let count = Darwin.read(fd, &buffer, buffer.count)
            if count > 0 {
                return Data(buffer[0..<count])
            } else if count == 0 {
                return Data()
            } else {
                let err = errno
                if err == EINTR { continue }
                if err == EBADF { return Data() }
                throw POSIXPipeProcessError.readFailed(err)
            }
        }
    }

    /// Closes FDs and synchronously terminates the entire child process group (`SIGTERM` -> grace -> `SIGKILL`).
    public func terminateProcessGroupSynchronously(gracePeriod: TimeInterval = 0.25) {
        let snapshot: (pid: pid_t, writeFD: Int32, readFD: Int32) = state.withLock { s in
            let out = (s.pid, s.parentWriteFD, s.parentReadFD)
            s.parentWriteFD = -1
            s.parentReadFD = -1
            s.terminated = true
            s.pid = 0
            return out
        }

        if snapshot.writeFD >= 0 {
            Darwin.close(snapshot.writeFD)
        }
        if snapshot.readFD >= 0 {
            Darwin.close(snapshot.readFD)
        }

        guard snapshot.pid > 0 else { return }

        // Signal the entire process group first so Chromium renderers/GPU helpers exit cleanly.
        _ = Darwin.kill(-snapshot.pid, SIGTERM)
        _ = Darwin.kill(snapshot.pid, SIGTERM)

        let deadline = Date().addingTimeInterval(max(0.02, gracePeriod))
        var status: Int32 = 0
        var reaped = false
        while Date() < deadline {
            let res = waitpid(snapshot.pid, &status, WNOHANG)
            if res == snapshot.pid || (res < 0 && errno == ECHILD) {
                reaped = true
                break
            }
            usleep(10_000) // 10ms
        }

        if !reaped {
            _ = Darwin.kill(-snapshot.pid, SIGKILL)
            _ = Darwin.kill(snapshot.pid, SIGKILL)
            _ = waitpid(snapshot.pid, &status, 0)
        }
    }

    private func markTerminatedAndCloseFDs() {
        let fds: (Int32, Int32) = state.withLock { s in
            let out = (s.parentWriteFD, s.parentReadFD)
            s.parentWriteFD = -1
            s.parentReadFD = -1
            s.terminated = true
            s.pid = 0
            return out
        }
        if fds.0 >= 0 { Darwin.close(fds.0) }
        if fds.1 >= 0 { Darwin.close(fds.1) }
    }
}
