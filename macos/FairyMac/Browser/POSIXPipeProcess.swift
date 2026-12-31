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
/// - Child-side descriptors duplicated to `>= 5` (`F_DUPFD_CLOEXEC`) before `posix_spawn` +
///   `POSIX_SPAWN_CLOEXEC_DEFAULT` so low FDs (0/1/2/3/4) are never clobbered or leaked.
/// - `F_SETNOSIGPIPE` passed by integer value `Int32(1)` + process-wide `SIGPIPE` ignore.
/// - Reference-counted FD lifecycle with a wakeup pipe and `poll()` so `terminateProcessGroupSynchronously`
///   never closes descriptors concurrently with in-flight `readChunk` / `writeAll` calls.
/// - Isolated process group (`POSIX_SPAWN_SETPGROUP`, `pgid == pid`) so termination reaps the
///   entire browser tree (`kill(-pid, SIGTERM)` -> grace -> `SIGKILL`) with zero orphan helpers.
/// - Zero open TCP localhost ports (no `--remote-debugging-port`).
public final class POSIXPipeProcess: @unchecked Sendable {
    private static let installSigPipeIgnoreOnce: Void = {
        _ = Darwin.signal(SIGPIPE, SIG_IGN)
    }()

    private struct State {
        var pid: pid_t = 0
        var parentWriteFD: Int32 = -1 // Connected to child FD 3
        var parentReadFD: Int32 = -1  // Connected to child FD 4
        var wakeupReadFD: Int32 = -1
        var wakeupWriteFD: Int32 = -1
        var activeWriteOps: Int = 0
        var activeReadOps: Int = 0
        var closing: Bool = false
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    public let executablePath: String
    public let arguments: [String]

    public init(executablePath: String, arguments: [String]) throws {
        _ = Self.installSigPipeIgnoreOnce
        self.executablePath = executablePath
        self.arguments = arguments

        var toChildPipe: [Int32] = [-1, -1]   // [0] = child reads (FD 3), [1] = parent writes
        var fromChildPipe: [Int32] = [-1, -1] // [0] = parent reads, [1] = child writes (FD 4)
        var wakeupPipe: [Int32] = [-1, -1]    // [0] = poll wakeup read, [1] = wakeup write

        func closeIfValid(_ fd: inout Int32) {
            if fd >= 0 {
                Darwin.close(fd)
                fd = -1
            }
        }

        var highChildRead: Int32 = -1
        var highChildWrite: Int32 = -1

        func cleanupAllPipes() {
            closeIfValid(&toChildPipe[0])
            closeIfValid(&toChildPipe[1])
            closeIfValid(&fromChildPipe[0])
            closeIfValid(&fromChildPipe[1])
            closeIfValid(&wakeupPipe[0])
            closeIfValid(&wakeupPipe[1])
            closeIfValid(&highChildRead)
            closeIfValid(&highChildWrite)
        }

        guard Darwin.pipe(&toChildPipe) == 0 else {
            throw POSIXPipeProcessError.pipeCreationFailed(errno)
        }
        guard Darwin.pipe(&fromChildPipe) == 0 else {
            let err = errno
            cleanupAllPipes()
            throw POSIXPipeProcessError.pipeCreationFailed(err)
        }
        guard Darwin.pipe(&wakeupPipe) == 0 else {
            let err = errno
            cleanupAllPipes()
            throw POSIXPipeProcessError.pipeCreationFailed(err)
        }

        // Set FD_CLOEXEC on all pipe descriptors immediately.
        for fd in [toChildPipe[0], toChildPipe[1], fromChildPipe[0], fromChildPipe[1], wakeupPipe[0], wakeupPipe[1]] {
            if fcntl(fd, F_SETFD, FD_CLOEXEC) == -1 {
                let err = errno
                cleanupAllPipes()
                throw POSIXPipeProcessError.pipeCreationFailed(err)
            }
        }

        // Pass integer value Int32(1) to F_SETNOSIGPIPE (NEVER a pointer) and verify return code.
        if fcntl(toChildPipe[1], F_SETNOSIGPIPE, Int32(1)) == -1 {
            let err = errno
            cleanupAllPipes()
            throw POSIXPipeProcessError.pipeCreationFailed(err)
        }
        _ = fcntl(wakeupPipe[1], F_SETNOSIGPIPE, Int32(1))

        // Configure wakeup pipe and parentReadFD non-blocking so poll()-driven reads never stall on close.
        for fd in [fromChildPipe[0], wakeupPipe[0], wakeupPipe[1]] {
            let currentFlags = fcntl(fd, F_GETFL, Int32(0))
            if currentFlags == -1 || fcntl(fd, F_SETFL, currentFlags | O_NONBLOCK) == -1 {
                let err = errno
                cleanupAllPipes()
                throw POSIXPipeProcessError.pipeCreationFailed(err)
            }
        }

        // Relocate child-side pipe ends to FDs >= 5 with CLOEXEC before spawning so dup2(->3/4)
        // can never collide with or clobber stdin(0)/stdout(1)/stderr(2)/FD 3/FD 4.
        highChildRead = fcntl(toChildPipe[0], F_DUPFD_CLOEXEC, Int32(5))
        if highChildRead < 0 {
            let err = errno
            cleanupAllPipes()
            throw POSIXPipeProcessError.pipeCreationFailed(err)
        }
        closeIfValid(&toChildPipe[0])

        highChildWrite = fcntl(fromChildPipe[1], F_DUPFD_CLOEXEC, Int32(5))
        if highChildWrite < 0 {
            let err = errno
            cleanupAllPipes()
            throw POSIXPipeProcessError.pipeCreationFailed(err)
        }
        closeIfValid(&fromChildPipe[1])

        var fileActions: posix_spawn_file_actions_t?
        let initActionsStatus = posix_spawn_file_actions_init(&fileActions)
        guard initActionsStatus == 0 else {
            cleanupAllPipes()
            throw POSIXPipeProcessError.spawnFailed(initActionsStatus)
        }
        defer { posix_spawn_file_actions_destroy(&fileActions) }

        // Redirect child stdin/stdout/stderr to /dev/null first, then map high child ends to FD 3 & FD 4.
        let fileActionStatuses: [Int32] = [
            posix_spawn_file_actions_addopen(&fileActions, STDIN_FILENO, "/dev/null", O_RDONLY, 0),
            posix_spawn_file_actions_addopen(&fileActions, STDOUT_FILENO, "/dev/null", O_WRONLY, 0),
            posix_spawn_file_actions_addopen(&fileActions, STDERR_FILENO, "/dev/null", O_WRONLY, 0),
            posix_spawn_file_actions_adddup2(&fileActions, highChildRead, 3),
            posix_spawn_file_actions_adddup2(&fileActions, highChildWrite, 4),
            posix_spawn_file_actions_addclose(&fileActions, highChildRead),
            posix_spawn_file_actions_addclose(&fileActions, highChildWrite),
        ]
        if let failedAction = fileActionStatuses.first(where: { $0 != 0 }) {
            cleanupAllPipes()
            throw POSIXPipeProcessError.spawnFailed(failedAction)
        }

        var attr: posix_spawnattr_t?
        let initAttrStatus = posix_spawnattr_init(&attr)
        guard initAttrStatus == 0 else {
            cleanupAllPipes()
            throw POSIXPipeProcessError.spawnFailed(initAttrStatus)
        }
        defer { posix_spawnattr_destroy(&attr) }

        // Isolate child process group AND close all descriptors not explicitly acted upon by fileActions.
        let flags: Int16 = Int16(POSIX_SPAWN_SETPGROUP | POSIX_SPAWN_CLOEXEC_DEFAULT)
        let setFlagsStatus = posix_spawnattr_setflags(&attr, flags)
        let setPgroupStatus = posix_spawnattr_setpgroup(&attr, 0)
        if setFlagsStatus != 0 {
            cleanupAllPipes()
            throw POSIXPipeProcessError.spawnFailed(setFlagsStatus)
        }
        if setPgroupStatus != 0 {
            cleanupAllPipes()
            throw POSIXPipeProcessError.spawnFailed(setPgroupStatus)
        }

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

        // Parent closes relocated child-side descriptors unconditionally.
        closeIfValid(&highChildRead)
        closeIfValid(&highChildWrite)

        guard spawnStatus == 0, childPID > 0 else {
            cleanupAllPipes()
            throw POSIXPipeProcessError.spawnFailed(spawnStatus)
        }

        let spawnedPID = childPID
        let parentWriteFD = toChildPipe[1]
        let parentReadFD = fromChildPipe[0]
        let wakeupReadFD = wakeupPipe[0]
        let wakeupWriteFD = wakeupPipe[1]
        self.state.withLock { s in
            s.pid = spawnedPID
            s.parentWriteFD = parentWriteFD
            s.parentReadFD = parentReadFD
            s.wakeupReadFD = wakeupReadFD
            s.wakeupWriteFD = wakeupWriteFD
            s.closing = false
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
            guard !s.closing, s.pid > 0 else { return 0 }
            return s.pid
        }
        guard currentPID > 0 else { return false }
        var status: Int32 = 0
        let waited = waitpid(currentPID, &status, WNOHANG)
        if waited == currentPID {
            markTerminatedAndRequestClose()
            return false
        }
        return kill(currentPID, 0) == 0
    }

    /// Writes all bytes to the child's FD 3 pipe synchronously with refcounted FD protection.
    public func writeAll(_ data: Data) throws {
        let fd: Int32 = state.withLock { s in
            guard !s.closing, s.parentWriteFD >= 0 else { return -1 }
            s.activeWriteOps += 1
            return s.parentWriteFD
        }
        guard fd >= 0 else {
            throw POSIXPipeProcessError.processNotRunning
        }

        defer {
            let fdToClose: Int32 = state.withLock { s in
                s.activeWriteOps -= 1
                if s.closing && s.activeWriteOps == 0 && s.parentWriteFD >= 0 {
                    let closingFD = s.parentWriteFD
                    s.parentWriteFD = -1
                    return closingFD
                }
                return -1
            }
            if fdToClose >= 0 {
                Darwin.close(fdToClose)
            }
        }

        try data.withUnsafeBytes { rawBuf in
            guard let base = rawBuf.baseAddress else { return }
            var offset = 0
            let total = rawBuf.count
            while offset < total {
                if state.withLock({ $0.closing }) {
                    throw POSIXPipeProcessError.processNotRunning
                }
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

    /// Reads up to `maxBytes` from the child's FD 4 pipe using `poll()` with a wakeup pipe
    /// so concurrent termination wakes cleanly without racing `close(fd)`. Returns empty `Data` on EOF/close.
    public func readChunk(maxBytes: Int = 65_536) throws -> Data {
        let pair: (readFD: Int32, wakeFD: Int32) = state.withLock { s in
            guard !s.closing, s.parentReadFD >= 0, s.wakeupReadFD >= 0 else { return (-1, -1) }
            s.activeReadOps += 1
            return (s.parentReadFD, s.wakeupReadFD)
        }
        guard pair.readFD >= 0, pair.wakeFD >= 0 else {
            return Data()
        }

        defer {
            let toClose: (Int32, Int32) = state.withLock { s in
                s.activeReadOps -= 1
                if s.closing && s.activeReadOps == 0 {
                    let r = s.parentReadFD
                    let w = s.wakeupReadFD
                    s.parentReadFD = -1
                    s.wakeupReadFD = -1
                    return (r, w)
                }
                return (-1, -1)
            }
            if toClose.0 >= 0 { Darwin.close(toClose.0) }
            if toClose.1 >= 0 { Darwin.close(toClose.1) }
        }

        var buffer = [UInt8](repeating: 0, count: max(1024, maxBytes))
        while true {
            if state.withLock({ $0.closing }) {
                return Data()
            }

            var fds = [
                pollfd(fd: pair.readFD, events: Int16(POLLIN), revents: 0),
                pollfd(fd: pair.wakeFD, events: Int16(POLLIN), revents: 0),
            ]
            let pollResult = Darwin.poll(&fds, nfds_t(fds.count), -1)
            if pollResult < 0 {
                let err = errno
                if err == EINTR { continue }
                throw POSIXPipeProcessError.readFailed(err)
            }

            // Drain any readable bytes from FD 4 BEFORE acting on wakeup pipe EOF so final buffered frames are not lost.
            if (fds[0].revents & Int16(POLLIN)) != 0 {
                let count = Darwin.read(pair.readFD, &buffer, buffer.count)
                if count > 0 {
                    return Data(buffer[0..<count])
                } else if count == 0 {
                    return Data()
                } else {
                    let err = errno
                    if err == EINTR || err == EAGAIN || err == EWOULDBLOCK {
                        if (fds[1].revents & Int16(POLLIN | POLLHUP | POLLERR | POLLNVAL)) != 0 {
                            return Data()
                        }
                        continue
                    }
                    if err == EBADF { return Data() }
                    throw POSIXPipeProcessError.readFailed(err)
                }
            }

            // Termination wakeup signaled -> exit cleanly with EOF.
            if (fds[1].revents & Int16(POLLIN | POLLHUP | POLLERR | POLLNVAL)) != 0 {
                return Data()
            }

            if (fds[0].revents & Int16(POLLHUP | POLLERR)) != 0 {
                let count = Darwin.read(pair.readFD, &buffer, buffer.count)
                if count > 0 {
                    return Data(buffer[0..<count])
                }
                return Data()
            }

            if (fds[0].revents & Int16(POLLNVAL)) != 0 {
                return Data()
            }
        }
    }

    /// Signals wakeup pipe, releases unused FDs safely (deferring busy FDs to their owning I/O call),
    /// and synchronously terminates the entire child process group (`SIGTERM` -> grace -> `SIGKILL`).
    public func terminateProcessGroupSynchronously(gracePeriod: TimeInterval = 0.25) {
        let snapshot = beginCloseAndTakeSnapshot()

        if snapshot.wakeupWriteFD >= 0 {
            var byte: UInt8 = 1
            _ = Darwin.write(snapshot.wakeupWriteFD, &byte, 1)
            Darwin.close(snapshot.wakeupWriteFD)
        }
        if snapshot.writeFDToClose >= 0 {
            Darwin.close(snapshot.writeFDToClose)
        }
        if snapshot.readFDToClose >= 0 {
            Darwin.close(snapshot.readFDToClose)
        }
        if snapshot.wakeupReadFDToClose >= 0 {
            Darwin.close(snapshot.wakeupReadFDToClose)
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
            while true {
                let res = waitpid(snapshot.pid, &status, 0)
                if res < 0 && errno == EINTR {
                    continue
                }
                break
            }
        }
    }

    private func markTerminatedAndRequestClose() {
        let snapshot = beginCloseAndTakeSnapshot()
        if snapshot.wakeupWriteFD >= 0 {
            var byte: UInt8 = 1
            _ = Darwin.write(snapshot.wakeupWriteFD, &byte, 1)
            Darwin.close(snapshot.wakeupWriteFD)
        }
        if snapshot.writeFDToClose >= 0 { Darwin.close(snapshot.writeFDToClose) }
        if snapshot.readFDToClose >= 0 { Darwin.close(snapshot.readFDToClose) }
        if snapshot.wakeupReadFDToClose >= 0 { Darwin.close(snapshot.wakeupReadFDToClose) }
    }

    private func beginCloseAndTakeSnapshot() -> (
        pid: pid_t,
        wakeupWriteFD: Int32,
        writeFDToClose: Int32,
        readFDToClose: Int32,
        wakeupReadFDToClose: Int32
    ) {
        state.withLock { s in
            s.closing = true
            let pid = s.pid
            s.pid = 0

            let wakeWrite = s.wakeupWriteFD
            s.wakeupWriteFD = -1

            var writeToClose: Int32 = -1
            if s.activeWriteOps == 0 && s.parentWriteFD >= 0 {
                writeToClose = s.parentWriteFD
                s.parentWriteFD = -1
            }

            var readToClose: Int32 = -1
            var wakeReadToClose: Int32 = -1
            if s.activeReadOps == 0 {
                if s.parentReadFD >= 0 {
                    readToClose = s.parentReadFD
                    s.parentReadFD = -1
                }
                if s.wakeupReadFD >= 0 {
                    wakeReadToClose = s.wakeupReadFD
                    s.wakeupReadFD = -1
                }
            }

            return (pid, wakeWrite, writeToClose, readToClose, wakeReadToClose)
        }
    }
}
