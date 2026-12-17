//! Turns screen frames into compact updates: only the 64-pixel tiles that
//! changed since the previous frame are sent, merged into rectangles and
//! JPEG-encoded in parallel.
//!
//! Wire format of one binary message (little endian):
//!
//! ```text
//! u8 kind = 1 | u8 flags (bit 0: last message of the frame) | u32 seq | u16 count
//! count × ( u16 x | u16 y | u16 w | u16 h | u32 len | len bytes of JPEG )
//! ```

use anyhow::{Context, Result};
use jpeg_encoder::{ColorType, Encoder, SamplingFactor};

use super::capture::{Frame, PixelOrder};

pub const TILE: u32 = 64;
/// Tallest rectangle, in tiles; taller areas are split into bands that
/// encode in parallel.
const MAX_BAND_TILES: u32 = 4;
/// Target size of one message; a single larger rectangle still goes alone.
const MESSAGE_TARGET: usize = 1024 * 1024;
pub const KIND_RECTS: u8 = 1;
pub const FLAG_FRAME_END: u8 = 1;

/// Tightly packed pixels.
#[derive(Default)]
pub struct Image {
    pub width: u32,
    pub height: u32,
    pub order: Option<PixelOrder>,
    pub data: Vec<u8>,
}

impl Image {
    fn same_shape(&self, other: &Image) -> bool {
        self.width == other.width && self.height == other.height && self.order == other.order
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Rect {
    pub x: u32,
    pub y: u32,
    pub w: u32,
    pub h: u32,
}

/// Copies a frame into `out`, optionally halving both dimensions with a
/// 2×2 box filter.
pub fn normalize(frame: &Frame, half: bool, out: &mut Image) {
    let row = frame.width as usize * 4;
    out.order = Some(frame.order);
    out.data.clear();
    if half && frame.width >= 2 && frame.height >= 2 {
        let (w, h) = (frame.width / 2, frame.height / 2);
        out.width = w;
        out.height = h;
        out.data.reserve(w as usize * h as usize * 4);
        for y in 0..h as usize {
            let top = &frame.data[2 * y * frame.stride..][..row];
            let bottom = &frame.data[(2 * y + 1) * frame.stride..][..row];
            for x in 0..w as usize {
                let a = &top[8 * x..8 * x + 8];
                let b = &bottom[8 * x..8 * x + 8];
                for c in 0..4 {
                    let sum = a[c] as u16 + a[c + 4] as u16 + b[c] as u16 + b[c + 4] as u16;
                    out.data.push(((sum + 2) / 4) as u8);
                }
            }
        }
    } else {
        out.width = frame.width;
        out.height = frame.height;
        if frame.stride == row {
            out.data
                .extend_from_slice(&frame.data[..row * frame.height as usize]);
        } else {
            for y in 0..frame.height as usize {
                out.data
                    .extend_from_slice(&frame.data[y * frame.stride..][..row]);
            }
        }
    }
}

/// The whole image, in bands.
pub fn full_rects(image: &Image) -> Vec<Rect> {
    let band = TILE * MAX_BAND_TILES;
    (0..image.height)
        .step_by(band as usize)
        .map(|y| Rect {
            x: 0,
            y,
            w: image.width,
            h: band.min(image.height - y),
        })
        .collect()
}

/// Rectangles covering every tile that differs from `previous`.
pub fn dirty_rects(previous: Option<&Image>, current: &Image) -> Vec<Rect> {
    let Some(previous) = previous.filter(|p| p.same_shape(current)) else {
        return full_rects(current);
    };
    let (width, height) = (current.width, current.height);
    let columns = width.div_ceil(TILE) as usize;
    let rows = height.div_ceil(TILE) as usize;
    let stride = width as usize * 4;
    let mut dirty = vec![false; columns * rows];
    for y in 0..height as usize {
        let start = y * stride;
        let (old, new) = (
            &previous.data[start..start + stride],
            &current.data[start..start + stride],
        );
        if old == new {
            continue;
        }
        let tile_row = y / TILE as usize;
        for column in 0..columns {
            let flag = &mut dirty[tile_row * columns + column];
            if *flag {
                continue;
            }
            let from = column * TILE as usize * 4;
            let to = ((column + 1) * TILE as usize * 4).min(stride);
            if old[from..to] != new[from..to] {
                *flag = true;
            }
        }
    }

    // Runs of dirty tiles per row; a one-tile gap is bridged because a
    // separate JPEG costs more than re-sending one unchanged tile.
    let mut rects = Vec::new();
    let mut open: Vec<(usize, usize, u32, u32)> = Vec::new(); // (from, to, top row, tile rows)
    for row in 0..rows {
        let mut spans = Vec::new();
        let mut column = 0;
        while column < columns {
            if !dirty[row * columns + column] {
                column += 1;
                continue;
            }
            let from = column;
            let mut to = column + 1;
            loop {
                while to < columns && dirty[row * columns + to] {
                    to += 1;
                }
                if to + 1 < columns && dirty[row * columns + to + 1] {
                    to += 2;
                    continue;
                }
                break;
            }
            spans.push((from, to));
            column = to;
        }
        let mut next = Vec::with_capacity(spans.len());
        for (from, to) in spans {
            if let Some(index) = open
                .iter()
                .position(|o| o.0 == from && o.1 == to && o.3 < MAX_BAND_TILES)
            {
                let mut rect = open.swap_remove(index);
                rect.3 += 1;
                next.push(rect);
            } else {
                next.push((from, to, row as u32, 1));
            }
        }
        rects.append(&mut open);
        open = next;
    }
    rects.extend(open);
    rects
        .into_iter()
        .map(|(from, to, top, tiles)| {
            let x = from as u32 * TILE;
            let y = top * TILE;
            Rect {
                x,
                y,
                w: (to as u32 * TILE).min(width) - x,
                h: ((top + tiles) * TILE).min(height) - y,
            }
        })
        .collect()
}

fn encode_one(image: &Image, rect: Rect, quality: u8, scratch: &mut Vec<u8>) -> Result<Vec<u8>> {
    let stride = image.width as usize * 4;
    let pixels: &[u8] = if rect.x == 0 && rect.w == image.width {
        &image.data[rect.y as usize * stride..(rect.y + rect.h) as usize * stride]
    } else {
        scratch.clear();
        let row = rect.w as usize * 4;
        for y in rect.y..rect.y + rect.h {
            let start = y as usize * stride + rect.x as usize * 4;
            scratch.extend_from_slice(&image.data[start..start + row]);
        }
        scratch
    };
    let mut out = Vec::with_capacity(rect.w as usize * rect.h as usize / 4);
    let mut encoder = Encoder::new(&mut out, quality);
    // Full chroma keeps coloured text sharp once quality is high enough for
    // it to matter.
    encoder.set_sampling_factor(if quality >= 85 {
        SamplingFactor::R_4_4_4
    } else {
        SamplingFactor::R_4_2_0
    });
    let color = match image.order {
        Some(PixelOrder::Bgra) => ColorType::Bgra,
        _ => ColorType::Rgba,
    };
    encoder
        .encode(pixels, rect.w as u16, rect.h as u16, color)
        .context("JPEG encoding failed")?;
    Ok(out)
}

/// Encodes every rectangle, spread over the available cores.
pub fn encode_rects(image: &Image, rects: &[Rect], quality: u8) -> Result<Vec<Vec<u8>>> {
    let workers = std::thread::available_parallelism()
        .map(|n| n.get())
        .unwrap_or(2)
        .min(8)
        .min(rects.len())
        .max(1);
    if workers == 1 {
        let mut scratch = Vec::new();
        return rects
            .iter()
            .map(|rect| encode_one(image, *rect, quality, &mut scratch))
            .collect();
    }
    // Largest first, dealt round-robin, so the work is roughly even.
    let mut order: Vec<usize> = (0..rects.len()).collect();
    order.sort_by_key(|&i| std::cmp::Reverse(rects[i].w * rects[i].h));
    let mut results: Vec<Option<Result<Vec<u8>>>> = (0..rects.len()).map(|_| None).collect();
    std::thread::scope(|scope| {
        let handles: Vec<_> = (0..workers)
            .map(|worker| {
                let jobs: Vec<usize> = order
                    .iter()
                    .copied()
                    .skip(worker)
                    .step_by(workers)
                    .collect();
                scope.spawn(move || {
                    let mut scratch = Vec::new();
                    jobs.into_iter()
                        .map(|i| (i, encode_one(image, rects[i], quality, &mut scratch)))
                        .collect::<Vec<_>>()
                })
            })
            .collect();
        for handle in handles {
            for (i, result) in handle.join().expect("encoder thread panicked") {
                results[i] = Some(result);
            }
        }
    });
    results
        .into_iter()
        .map(|r| r.expect("every rectangle is encoded"))
        .collect()
}

/// Packs encoded rectangles into messages of about `MESSAGE_TARGET` bytes.
pub fn pack(seq: u32, rects: &[Rect], encoded: &[Vec<u8>]) -> Vec<Vec<u8>> {
    let mut messages: Vec<(Vec<u8>, u16)> = Vec::new();
    for (rect, jpeg) in rects.iter().zip(encoded) {
        let entry = 12 + jpeg.len();
        let start_new = match messages.last() {
            None => true,
            Some((message, count)) => message.len() + entry > MESSAGE_TARGET || *count == u16::MAX,
        };
        if start_new {
            let mut message = Vec::with_capacity(entry.max(MESSAGE_TARGET / 4) + 8);
            message.extend_from_slice(&[KIND_RECTS, 0]);
            message.extend_from_slice(&seq.to_le_bytes());
            message.extend_from_slice(&0u16.to_le_bytes());
            messages.push((message, 0));
        }
        let (message, count) = messages.last_mut().expect("a message was just added");
        for value in [rect.x, rect.y, rect.w, rect.h] {
            message.extend_from_slice(&(value as u16).to_le_bytes());
        }
        message.extend_from_slice(&(jpeg.len() as u32).to_le_bytes());
        message.extend_from_slice(jpeg);
        *count += 1;
    }
    let total = messages.len();
    messages
        .into_iter()
        .enumerate()
        .map(|(index, (mut message, count))| {
            message[6..8].copy_from_slice(&count.to_le_bytes());
            if index + 1 == total {
                message[1] = FLAG_FRAME_END;
            }
            message
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn image(width: u32, height: u32, fill: u8) -> Image {
        Image {
            width,
            height,
            order: Some(PixelOrder::Rgba),
            data: vec![fill; (width * height * 4) as usize],
        }
    }

    fn paint(image: &mut Image, x: u32, y: u32, value: u8) {
        let at = ((y * image.width + x) * 4) as usize;
        image.data[at] = value;
    }

    #[test]
    fn first_and_resized_frames_are_sent_whole_in_bands() {
        let current = image(300, 700, 0);
        let rects = dirty_rects(None, &current);
        assert_eq!(rects.len(), 3, "{rects:?}"); // 256 + 256 + 188 rows
        assert!(rects.iter().all(|r| r.x == 0 && r.w == 300));
        assert_eq!(rects.iter().map(|r| r.h).sum::<u32>(), 700);
        assert_eq!(dirty_rects(Some(&image(10, 10, 0)), &current).len(), 3);
    }

    #[test]
    fn only_changed_tiles_are_sent() {
        let previous = image(640, 480, 0);
        let mut current = image(640, 480, 0);
        assert!(dirty_rects(Some(&previous), &current).is_empty());

        paint(&mut current, 5, 5, 9); // tile (0, 0)
        paint(&mut current, 639, 479, 9); // last tile, clipped to the image
        let rects = dirty_rects(Some(&previous), &current);
        assert_eq!(
            rects,
            vec![
                Rect {
                    x: 0,
                    y: 0,
                    w: 64,
                    h: 64
                },
                Rect {
                    x: 576,
                    y: 448,
                    w: 64,
                    h: 32
                },
            ]
        );
    }

    #[test]
    fn neighbouring_tiles_merge_and_small_gaps_are_bridged() {
        let previous = image(640, 480, 0);
        let mut current = image(640, 480, 0);
        // Columns 0 and 2 of tile rows 0 and 1: one rectangle over the gap.
        for (x, y) in [(1, 1), (130, 1), (1, 70), (130, 70)] {
            paint(&mut current, x, y, 1);
        }
        assert_eq!(
            dirty_rects(Some(&previous), &current),
            vec![Rect {
                x: 0,
                y: 0,
                w: 192,
                h: 128
            }]
        );
    }

    #[test]
    fn tall_changes_are_split_into_bands() {
        let previous = image(64, 640, 0);
        let current = image(64, 640, 7);
        let rects = dirty_rects(Some(&previous), &current);
        assert_eq!(rects.len(), 3);
        assert_eq!(
            rects[0],
            Rect {
                x: 0,
                y: 0,
                w: 64,
                h: 256
            }
        );
    }

    #[test]
    fn halving_averages_pixel_blocks() {
        let frame = Frame {
            width: 4,
            height: 2,
            stride: 20, // padded rows
            order: PixelOrder::Bgra,
            data: (0..40)
                .map(|i| {
                    if i % 20 < 16 {
                        (i % 20) as u8 * 10
                    } else {
                        255
                    }
                })
                .collect(),
        };
        let mut out = Image::default();
        normalize(&frame, true, &mut out);
        assert_eq!((out.width, out.height), (2, 1));
        // Channel 0 of the first block: (0 + 40 + 0 + 40) / 4.
        assert_eq!(out.data[0], 20);
        normalize(&frame, false, &mut out);
        assert_eq!(out.data.len(), 4 * 2 * 4);
        assert_eq!(&out.data[16..20], &frame.data[20..24]);
    }

    /// Throughput of the per-frame work. Run with
    /// `cargo test --release encode_benchmark -- --ignored --nocapture`.
    #[test]
    #[ignore]
    fn encode_benchmark() {
        for (width, height) in [(1600, 900), (1920, 1080), (2560, 1440)] {
            // Text-like content: dark background, dense light glyph strokes.
            let mut current = image(width, height, 24);
            let mut state = 0x2545_f491_u32;
            for y in 0..height {
                for x in 0..width {
                    state ^= state << 13;
                    state ^= state >> 17;
                    state ^= state << 5;
                    if (y / 2) % 9 < 6 && state.is_multiple_of(5) {
                        let at = ((y * width + x) * 4) as usize;
                        current.data[at..at + 3].copy_from_slice(&[220, 220, 220]);
                    }
                }
            }
            let previous = image(width, height, 24);
            for quality in [40, 70, 90] {
                let runs = 10;
                let start = std::time::Instant::now();
                let mut bytes = 0;
                for _ in 0..runs {
                    let rects = dirty_rects(Some(&previous), &current);
                    let encoded = encode_rects(&current, &rects, quality).unwrap();
                    bytes += pack(1, &rects, &encoded)
                        .iter()
                        .map(Vec::len)
                        .sum::<usize>();
                }
                let per_frame = start.elapsed() / runs;
                println!(
                    "{width}x{height} q{quality}: {:>6.1} ms per full frame ({:.0} fps), {} KiB",
                    per_frame.as_secs_f64() * 1000.0,
                    1.0 / per_frame.as_secs_f64(),
                    bytes / runs as usize / 1024
                );
            }
            let unchanged = std::time::Instant::now();
            for _ in 0..10 {
                assert!(dirty_rects(Some(&current), &current).is_empty());
            }
            println!(
                "{width}x{height}: {:.2} ms to find no change",
                unchanged.elapsed().as_secs_f64() * 100.0
            );
        }
    }

    #[test]
    fn packs_rectangles_into_framed_messages() {
        let mut img = image(128, 64, 0);
        img.data
            .iter_mut()
            .enumerate()
            .for_each(|(i, b)| *b = (i % 251) as u8);
        let rects = vec![
            Rect {
                x: 0,
                y: 0,
                w: 64,
                h: 64,
            },
            Rect {
                x: 64,
                y: 0,
                w: 64,
                h: 64,
            },
        ];
        let encoded = encode_rects(&img, &rects, 80).unwrap();
        assert!(encoded.iter().all(|j| j.starts_with(&[0xff, 0xd8])));
        let messages = pack(7, &rects, &encoded);
        assert_eq!(messages.len(), 1);
        let m = &messages[0];
        assert_eq!((m[0], m[1]), (KIND_RECTS, FLAG_FRAME_END));
        assert_eq!(u32::from_le_bytes(m[2..6].try_into().unwrap()), 7);
        assert_eq!(u16::from_le_bytes(m[6..8].try_into().unwrap()), 2);
        assert_eq!(u16::from_le_bytes(m[8..10].try_into().unwrap()), 0);
        let len = u32::from_le_bytes(m[16..20].try_into().unwrap()) as usize;
        assert_eq!(&m[20..20 + len], &encoded[0][..]);
        assert_eq!(
            u16::from_le_bytes(m[20 + len..22 + len].try_into().unwrap()),
            64
        );
    }
}
