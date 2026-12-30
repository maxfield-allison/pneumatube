"""Forward a loopback proxy to a Unix socket and tunnel only the Gemini API."""

import asyncio
import ipaddress
import socket
import sys

SOCKET = "/run/egress/proxy.sock"
HOST = "generativelanguage.googleapis.com"
PORT = 443
HEADER_LIMIT = 8192


async def pipe(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    """Copy bytes until one end closes the tunnel."""
    try:
        while data := await reader.read(65536):
            writer.write(data)
            await writer.drain()
    except OSError:
        # Either side can hang up at any time. Closing ends the tunnel.
        return
    finally:
        writer.close()


async def tunnel(
    reader: asyncio.StreamReader,
    writer: asyncio.StreamWriter,
    other_reader: asyncio.StreamReader,
    other_writer: asyncio.StreamWriter,
) -> None:
    await asyncio.gather(pipe(reader, other_writer), pipe(other_reader, writer))


async def gateway(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    """Open only an exact CONNECT request to Google's public Gemini endpoint."""
    try:
        async with asyncio.timeout(15):
            header = await reader.readuntil(b"\r\n\r\n")
            method, authority, version = header.split(b"\r\n", 1)[0].split()
            if (method, authority, version) != (b"CONNECT", f"{HOST}:{PORT}".encode(), b"HTTP/1.1"):
                raise ValueError("destination refused")
            infos = await asyncio.get_running_loop().getaddrinfo(
                HOST,
                PORT,
                family=socket.AF_INET,
                type=socket.SOCK_STREAM,
            )
            addresses = [info[4][0] for info in infos]
            if not addresses or not all(
                ipaddress.ip_address(address).is_global for address in addresses
            ):
                raise ValueError("destination is not public")
            # Connect to the numeric address we checked and keep TLS end to end.
            remote_reader, remote_writer = await asyncio.open_connection(addresses[0], PORT)
    except (OSError, ValueError, asyncio.IncompleteReadError, asyncio.LimitOverrunError):
        writer.write(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
        writer.close()
        return
    writer.write(b"HTTP/1.1 200 Connection Established\r\n\r\n")
    await tunnel(reader, writer, remote_reader, remote_writer)


async def forward(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    """Connect the isolated client's loopback to the gateway socket."""
    try:
        remote_reader, remote_writer = await asyncio.open_unix_connection(SOCKET)
    except OSError:
        writer.close()
        return
    await tunnel(reader, writer, remote_reader, remote_writer)


async def main(mode: str) -> None:
    if mode == "egress":
        server = await asyncio.start_unix_server(gateway, SOCKET, limit=HEADER_LIMIT)
    else:
        server = await asyncio.start_server(forward, "127.0.0.1", 8888)
    async with server:
        await server.serve_forever()


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1]))
