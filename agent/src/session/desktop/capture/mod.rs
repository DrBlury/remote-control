//! Screen capture backends.
//!
//! Linux talks to the X server directly (MIT-SHM when available, with the
//! cursor composited from XFixes); macOS and Windows stream frames through
//! xcap (ScreenCaptureKit and DXGI).

use std::time::Duration;

use anyhow::Result;
use serde::Serialize;

#[cfg(target_os = "linux")]
mod x11;
#[cfg(any(target_os = "macos", target_os = "windows"))]
mod xcap_backend;

/// Byte order of a frame's 4-byte pixels.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PixelOrder {
    Rgba,
    Bgra,
}

/// One captured screen image.
pub struct Frame {
    pub width: u32,
    pub height: u32,
    /// Bytes per row; at least `width * 4`.
    pub stride: usize,
    pub order: PixelOrder,
    pub data: Vec<u8>,
}

/// A monitor. Position and size are in the coordinate space pointer input
/// uses: pixels on Linux and Windows, points on macOS.
#[derive(Clone, Debug, Serialize)]
pub struct Display {
    pub id: u32,
    pub name: String,
    pub x: i32,
    pub y: i32,
    pub width: u32,
    pub height: u32,
    /// Physical pixels per unit of `width`.
    pub scale: f32,
    pub primary: bool,
}

impl Display {
    pub fn pixel_width(&self) -> u32 {
        (self.width as f32 * self.scale).round() as u32
    }
}

pub struct CaptureOptions {
    pub fps: u32,
    /// Ask the backend for frames at the display's logical size when it can
    /// downscale cheaply (ScreenCaptureKit on HiDPI displays).
    pub logical: bool,
}

/// Created and used on the capture thread only, so not required to be `Send`.
pub trait Capturer {
    /// Waits up to `timeout` for the next frame; `None` means the screen did
    /// not change.
    fn next_frame(&mut self, timeout: Duration) -> Result<Option<Frame>>;

    /// Hands a frame's buffer back for reuse.
    fn recycle(&mut self, _frame: Frame) {}

    /// Whether frames already come at the logical size.
    fn logical(&self) -> bool {
        false
    }
}

/// Why this machine cannot share its screen, if it cannot.
pub fn unavailable_reason() -> Option<String> {
    #[cfg(target_os = "linux")]
    {
        x11::unavailable_reason()
    }
    #[cfg(any(target_os = "macos", target_os = "windows"))]
    {
        None
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos", target_os = "windows")))]
    {
        Some("screen capture is not supported on this platform".into())
    }
}

pub fn displays() -> Result<Vec<Display>> {
    #[cfg(target_os = "linux")]
    {
        x11::displays()
    }
    #[cfg(any(target_os = "macos", target_os = "windows"))]
    {
        xcap_backend::displays()
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos", target_os = "windows")))]
    {
        anyhow::bail!("screen capture is not supported on this platform")
    }
}

pub fn open(display: &Display, options: &CaptureOptions) -> Result<Box<dyn Capturer>> {
    #[cfg(target_os = "linux")]
    {
        Ok(Box::new(x11::X11Capturer::open(display, options)?))
    }
    #[cfg(any(target_os = "macos", target_os = "windows"))]
    {
        Ok(Box::new(xcap_backend::XcapCapturer::open(
            display, options,
        )?))
    }
    #[cfg(not(any(target_os = "linux", target_os = "macos", target_os = "windows")))]
    {
        let _ = (display, options);
        anyhow::bail!("screen capture is not supported on this platform")
    }
}
