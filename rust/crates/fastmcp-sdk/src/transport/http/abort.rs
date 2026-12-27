//! A listener whose connections can all be cut at once.
//!
//! axum runs each connection in a task of its own, which dropping the serve
//! future does not stop.  Every stream this listener accepts fails its reads
//! and writes once the token is cancelled, which ends the connection's task
//! and drops the requests it was serving.

use std::{
    io,
    net::SocketAddr,
    pin::Pin,
    task::{Context, Poll},
};

use axum::serve::Listener;
use tokio::{
    io::{AsyncRead, AsyncWrite, ReadBuf},
    net::{TcpListener, TcpStream},
};
use tokio_util::sync::{CancellationToken, WaitForCancellationFutureOwned};

/// A [`TcpListener`] that accepts [`AbortableStream`]s.
pub(super) struct AbortableListener {
    listener: TcpListener,
    abort: CancellationToken,
}

impl AbortableListener {
    pub(super) fn new(listener: TcpListener, abort: CancellationToken) -> Self {
        Self { listener, abort }
    }
}

impl Listener for AbortableListener {
    type Io = AbortableStream;
    type Addr = SocketAddr;

    async fn accept(&mut self) -> (Self::Io, Self::Addr) {
        let (stream, address) = Listener::accept(&mut self.listener).await;
        (AbortableStream::new(stream, &self.abort), address)
    }

    fn local_addr(&self) -> io::Result<Self::Addr> {
        self.listener.local_addr()
    }
}

/// A connection that fails once its listener's token is cancelled.
pub(super) struct AbortableStream {
    stream: TcpStream,
    aborted: Pin<Box<WaitForCancellationFutureOwned>>,
}

impl AbortableStream {
    fn new(stream: TcpStream, abort: &CancellationToken) -> Self {
        Self {
            stream,
            aborted: Box::pin(abort.clone().cancelled_owned()),
        }
    }

    pub(super) fn local_addr(&self) -> io::Result<SocketAddr> {
        self.stream.local_addr()
    }

    /// Fails, and wakes the task when the token is cancelled later.
    fn check(&mut self, cx: &mut Context<'_>) -> io::Result<()> {
        match self.aborted.as_mut().poll(cx) {
            Poll::Ready(()) => Err(io::ErrorKind::ConnectionAborted.into()),
            Poll::Pending => Ok(()),
        }
    }
}

impl AsyncRead for AbortableStream {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        self.check(cx)?;
        Pin::new(&mut self.stream).poll_read(cx, buf)
    }
}

impl AsyncWrite for AbortableStream {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        self.check(cx)?;
        Pin::new(&mut self.stream).poll_write(cx, buf)
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        self.check(cx)?;
        Pin::new(&mut self.stream).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.stream).poll_shutdown(cx)
    }
}
