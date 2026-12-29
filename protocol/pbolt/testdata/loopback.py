"""Run with python3 protocol/pbolt/testdata/loopback.py ./packetd [lo0|lo]."""
import json
import os
import socket
import struct
import subprocess
import sys
import tempfile
import time
import zlib


def field(value):
    return struct.pack(">I", len(value)) + value


def frame(version, request_id, kind=1, status=0, crc=False, heartbeat=False):
    command = 0 if heartbeat else (1 if kind else 2)
    wire = b"\x01" if version == 1 else b"\x02\x01"
    wire += struct.pack(">BHBiB", kind, command, 1, request_id, 1)
    if version == 2:
        wire += bytes([crc])
    wire += struct.pack(">I", 3000) if kind else struct.pack(">H", status)
    name, header, body = b"", b"", b""
    if not heartbeat:
        body = b"request" if kind else b"reply"
        if kind:
            name = b"ExampleRequest"
            header = field(b"sofa_head_target_service") + field(b"example.Service")
            header += field(b"sofa_head_method_name") + field(f"call{request_id}".encode())
    wire += struct.pack(">HHI", len(name), len(header), len(body)) + name + header + body
    if crc:
        wire += struct.pack(">I", zlib.crc32(wire))
    return wire


def transfer(sender, receiver, data):
    sender.sendall(data)
    assert receiver.recv(len(data), socket.MSG_WAITALL) == data
    time.sleep(0.01)


def exercise(client, server):
    bad = bytearray(frame(2, 5, crc=True))
    bad[-1] ^= 1
    transfer(client, server, frame(1, 3, heartbeat=True) + frame(1, 4, kind=2) + bad)
    transfer(server, client, frame(1, 3, kind=0, heartbeat=True) + frame(2, 5, kind=0))
    one, two = frame(1, 1), frame(2, 2, crc=True)
    transfer(client, server, one[:7])
    transfer(client, server, one[7:] + two)
    transfer(server, client, frame(2, 2, 0, 7, True) + frame(1, 1, 0))
    transfer(client, server, frame(2, 6))
    transfer(server, client, frame(2, 6, 0))
    # Flush buffered BPF reads on macOS without capturing unrelated traffic.
    for _ in range(8):
        transfer(client, server, frame(1, 0, heartbeat=True) * 512)


def main():
    binary = os.path.abspath(sys.argv[1])
    iface = sys.argv[2] if len(sys.argv) > 2 else "lo0"
    with tempfile.TemporaryDirectory() as tmp, socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        listener.listen()
        listener.settimeout(3)
        port = listener.getsockname()[1]
        proc = subprocess.Popen(
            [binary, "watch", "--proto", f"bolt;{port}", "--ifaces", iface,
             "--no-promisc", "--console"], cwd=tmp, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, text=True)
        try:
            time.sleep(1)
            if proc.poll() is None:
                with socket.create_connection(listener.getsockname(), timeout=3) as client:
                    with listener.accept()[0] as server:
                        server.settimeout(3)
                        exercise(client, server)
                        time.sleep(3)
        finally:
            proc.terminate()
            try:
                output = proc.communicate(timeout=5)[0]
            except subprocess.TimeoutExpired:
                proc.kill()
                output = proc.communicate()[0]
        print(output)
        rows = [json.loads(s) for s in output.splitlines() if s.startswith("{")]
        rows = [r for r in rows if r.get("Proto") == "bolt"]
        assert sorted(r["Request"]["RequestID"] for r in rows) == [1, 2, 6], rows
        for row in rows:
            req, rsp = row["Request"], row["Response"]
            rid = req["RequestID"]
            assert req["Version"] == rsp["Version"] == (1 if rid == 1 else 2)
            assert req["Service"] == "example.Service" and req["Method"] == f"call{rid}"
            assert req["Timeout"] == 3000 and req["Size"] == 7 and rsp["Size"] == 5
            assert rsp["RequestID"] == rid and rsp["Status"] == (7 if rid == 2 else 0)
            assert rsp["Port"] == port and rsp["BusinessStatus"] == "unknown"


if __name__ == "__main__":
    main()
