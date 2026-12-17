//! X11 screen capture.
//!
//! Frames come from the root window through MIT-SHM, which shares one memory
//! segment with the X server instead of sending every frame over the socket.
//! Plain `GetImage` is the fallback for remote or restricted servers. The X
//! server leaves the pointer out of screen images, so it is drawn in from
//! XFixes.

use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::time::{Duration, Instant};

use anyhow::{Context, Result, bail};
use x11rb::connection::{Connection, RequestConnection};
use x11rb::protocol::randr::ConnectionExt as _;
use x11rb::protocol::shm::{self, ConnectionExt as _};
use x11rb::protocol::xfixes::{self, ConnectionExt as _};
use x11rb::protocol::xproto::{ConnectionExt as _, ImageFormat, ImageOrder, Window};
use x11rb::rust_connection::RustConnection;

use super::{CaptureOptions, Capturer, Display, Frame, PixelOrder};

pub fn unavailable_reason() -> Option<String> {
    if std::env::var_os("DISPLAY").is_none() {
        return Some(if std::env::var_os("WAYLAND_DISPLAY").is_some() {
            "Wayland sessions without XWayland are not supported".into()
        } else {
            "no graphical session (DISPLAY is not set)".into()
        });
    }
    match connect() {
        Ok(_) => None,
        Err(err) => Some(format!("{err:#}")),
    }
}

struct Server {
    conn: RustConnection,
    root: Window,
}

fn connect() -> Result<Server> {
    let (conn, screen) = x11rb::connect(None).context("cannot connect to the X display")?;
    let setup = conn.setup();
    let root_screen = &setup.roots[screen];
    let bits = setup
        .pixmap_formats
        .iter()
        .find(|f| f.depth == root_screen.root_depth)
        .map(|f| f.bits_per_pixel);
    if bits != Some(32) || setup.image_byte_order != ImageOrder::LSB_FIRST {
        bail!(
            "unsupported X display format (depth {}, {:?} bits per pixel)",
            root_screen.root_depth,
            bits
        );
    }
    let root = root_screen.root;
    Ok(Server { conn, root })
}

pub fn displays() -> Result<Vec<Display>> {
    let server = connect()?;
    let conn = &server.conn;
    let mut displays = Vec::new();
    if conn
        .extension_information(x11rb::protocol::randr::X11_EXTENSION_NAME)?
        .is_some()
        && conn.randr_query_version(1, 5)?.reply().is_ok()
        && let Ok(reply) = conn.randr_get_monitors(server.root, true)?.reply()
    {
        for (index, monitor) in reply.monitors.iter().enumerate() {
            let name = conn
                .get_atom_name(monitor.name)?
                .reply()
                .map(|r| String::from_utf8_lossy(&r.name).into_owned())
                .unwrap_or_else(|_| format!("Display {}", index + 1));
            displays.push(Display {
                id: index as u32,
                name,
                x: monitor.x.into(),
                y: monitor.y.into(),
                width: monitor.width.into(),
                height: monitor.height.into(),
                scale: 1.0,
                primary: monitor.primary,
            });
        }
    }
    if displays.is_empty() {
        let geometry = conn.get_geometry(server.root)?.reply()?;
        displays.push(Display {
            id: 0,
            name: "Screen".into(),
            x: 0,
            y: 0,
            width: geometry.width.into(),
            height: geometry.height.into(),
            scale: 1.0,
            primary: true,
        });
    }
    if !displays.iter().any(|d| d.primary) {
        displays[0].primary = true;
    }
    Ok(displays)
}

/// A shared memory segment attached to the X server.
struct Segment {
    id: shm::Seg,
    ptr: *mut libc::c_void,
    len: usize,
}

impl Drop for Segment {
    fn drop(&mut self) {
        // SAFETY: ptr and len describe a mapping created in Segment::attach.
        unsafe {
            libc::munmap(self.ptr, self.len);
        }
    }
}

impl Segment {
    fn attach(conn: &RustConnection, len: usize) -> Result<Self> {
        if conn
            .extension_information(shm::X11_EXTENSION_NAME)?
            .is_none()
        {
            bail!("MIT-SHM is not available");
        }
        conn.shm_query_version()?.reply()?;
        // SAFETY: plain libc calls; every result is checked and the
        // descriptor is owned right away.
        let fd = unsafe {
            let raw = libc::memfd_create(c"rc-desktop".as_ptr(), libc::MFD_CLOEXEC);
            if raw < 0 {
                bail!("memfd_create: {}", std::io::Error::last_os_error());
            }
            OwnedFd::from_raw_fd(raw)
        };
        // SAFETY: fd is a valid memfd; the mapping is checked below.
        let ptr = unsafe {
            if libc::ftruncate(fd.as_raw_fd(), len as libc::off_t) != 0 {
                bail!("ftruncate: {}", std::io::Error::last_os_error());
            }
            libc::mmap(
                std::ptr::null_mut(),
                len,
                libc::PROT_READ,
                libc::MAP_SHARED,
                fd.as_raw_fd(),
                0,
            )
        };
        if ptr == libc::MAP_FAILED {
            bail!("mmap: {}", std::io::Error::last_os_error());
        }
        let segment = Segment {
            id: conn.generate_id()?,
            ptr,
            len,
        };
        // The X server keeps its own reference to the memory and writes
        // screen images into it, so the segment is not read-only.
        conn.shm_attach_fd(segment.id, fd, false)?.check()?;
        Ok(segment)
    }

    fn bytes(&self, len: usize) -> &[u8] {
        // SAFETY: the mapping is len bytes long and stays mapped while self
        // lives; the X server only writes to it during ShmGetImage, which
        // has completed by the time this is called.
        unsafe { std::slice::from_raw_parts(self.ptr as *const u8, len.min(self.len)) }
    }
}

pub struct X11Capturer {
    server: Server,
    x: i16,
    y: i16,
    width: u16,
    height: u16,
    interval: Duration,
    due: Instant,
    shm: Option<Segment>,
    cursor: bool,
    spare: Vec<Vec<u8>>,
}

impl X11Capturer {
    pub fn open(display: &Display, options: &CaptureOptions) -> Result<Self> {
        let server = connect()?;
        let width = u16::try_from(display.width).context("display too wide")?;
        let height = u16::try_from(display.height).context("display too tall")?;
        let len = width as usize * height as usize * 4;
        let shm = match Segment::attach(&server.conn, len) {
            Ok(segment) => Some(segment),
            Err(err) => {
                tracing::info!(error = %err, "MIT-SHM unavailable, using GetImage");
                None
            }
        };
        let cursor = server
            .conn
            .extension_information(xfixes::X11_EXTENSION_NAME)?
            .is_some()
            && server.conn.xfixes_query_version(5, 0)?.reply().is_ok();
        Ok(Self {
            server,
            x: display.x as i16,
            y: display.y as i16,
            width,
            height,
            interval: Duration::from_secs(1) / options.fps.clamp(1, 60),
            due: Instant::now(),
            shm,
            cursor,
            spare: Vec::new(),
        })
    }

    fn grab(&mut self, buffer: &mut Vec<u8>) -> Result<()> {
        let conn = &self.server.conn;
        let len = self.width as usize * self.height as usize * 4;
        if let Some(segment) = &self.shm {
            let result = conn
                .shm_get_image(
                    self.server.root,
                    self.x,
                    self.y,
                    self.width,
                    self.height,
                    !0,
                    ImageFormat::Z_PIXMAP.into(),
                    segment.id,
                    0,
                )
                .map_err(anyhow::Error::from)
                .and_then(|cookie| cookie.reply().map_err(anyhow::Error::from));
            match result {
                Ok(_) => {
                    buffer.clear();
                    buffer.extend_from_slice(segment.bytes(len));
                    return Ok(());
                }
                Err(err) => {
                    tracing::info!(error = %err, "ShmGetImage failed, using GetImage");
                    self.shm = None;
                }
            }
        }
        let reply = conn
            .get_image(
                ImageFormat::Z_PIXMAP,
                self.server.root,
                self.x,
                self.y,
                self.width,
                self.height,
                !0,
            )?
            .reply()
            .context("GetImage failed")?;
        *buffer = reply.data;
        Ok(())
    }

    fn draw_cursor(&self, buffer: &mut [u8]) {
        let Ok(cookie) = self.server.conn.xfixes_get_cursor_image() else {
            return;
        };
        let Ok(cursor) = cookie.reply() else {
            return;
        };
        let left = cursor.x as i32 - cursor.xhot as i32 - self.x as i32;
        let top = cursor.y as i32 - cursor.yhot as i32 - self.y as i32;
        let (width, height) = (self.width as i32, self.height as i32);
        for cy in 0..cursor.height as i32 {
            let y = top + cy;
            if y < 0 || y >= height {
                continue;
            }
            for cx in 0..cursor.width as i32 {
                let x = left + cx;
                if x < 0 || x >= width {
                    continue;
                }
                let argb = cursor.cursor_image[(cy * cursor.width as i32 + cx) as usize];
                let alpha = argb >> 24;
                if alpha == 0 {
                    continue;
                }
                let at = ((y * width + x) * 4) as usize;
                let pixel = &mut buffer[at..at + 4];
                // Premultiplied ARGB over BGRX.
                let keep = 255 - alpha;
                for (channel, shift) in [(0, 0), (1, 8), (2, 16)] {
                    let source = (argb >> shift) & 0xff;
                    pixel[channel] = (source + (pixel[channel] as u32 * keep) / 255).min(255) as u8;
                }
            }
        }
    }
}

impl Capturer for X11Capturer {
    fn next_frame(&mut self, timeout: Duration) -> Result<Option<Frame>> {
        let now = Instant::now();
        if self.due > now {
            let wait = self.due - now;
            if wait > timeout {
                std::thread::sleep(timeout);
                return Ok(None);
            }
            std::thread::sleep(wait);
        }
        self.due = Instant::now() + self.interval;
        let mut buffer = self.spare.pop().unwrap_or_default();
        self.grab(&mut buffer)?;
        if self.cursor {
            self.draw_cursor(&mut buffer);
        }
        Ok(Some(Frame {
            width: self.width.into(),
            height: self.height.into(),
            stride: self.width as usize * 4,
            order: PixelOrder::Bgra,
            data: buffer,
        }))
    }

    fn recycle(&mut self, frame: Frame) {
        if self.spare.len() < 2 {
            self.spare.push(frame.data);
        }
    }
}

impl Drop for X11Capturer {
    fn drop(&mut self) {
        if let Some(segment) = &self.shm {
            let _ = self.server.conn.shm_detach(segment.id);
            let _ = self.server.conn.flush();
        }
    }
}
