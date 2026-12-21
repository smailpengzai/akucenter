package fb

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"encoding/binary"
	"hash/adler32"
	"hash/crc32"
)

// rgb565Rows 把 RGB565 影子帧转成 PNG 扫描线（每行 1 字节 filter=0 + RGB888）。
// 标准库 image/png 会遍历整幅图判断 Opaque、逐行挑 filter，在单核 A8 上很贵；
// 这里只做一次线性转换，不分配 85KB 的 RGBA 中间对象。
func rgb565Rows(frame []byte) []byte {
	rowBytes := Width*3 + 1 // 1 字节 filter + RGB
	raw := make([]byte, Height*rowBytes)
	for y := 0; y < Height; y++ {
		src, dst := y*Stride, y*rowBytes
		raw[dst] = 0 // filter: None
		for x := 0; x < Width; x++ {
			v := binary.LittleEndian.Uint16(frame[src+x*2:])
			i := dst + 1 + x*3
			raw[i] = uint8((v>>11)&0x1F) << 3
			raw[i+1] = uint8((v>>5)&0x3F) << 2
			raw[i+2] = uint8(v&0x1F) << 3
		}
	}
	return raw
}

func pngFromIDAT(z []byte) []byte {
	out := make([]byte, 0, len(z)+80)
	out = append(out, 0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n')
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], Width)
	binary.BigEndian.PutUint32(ihdr[4:], Height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // color type: truecolor RGB
	out = pngChunk(out, "IHDR", ihdr)
	out = pngChunk(out, "IDAT", z)
	return pngChunk(out, "IEND", nil)
}

func pngChunk(out []byte, typ string, data []byte) []byte {
	n := len(data)
	out = append(out, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	start := len(out)
	out = append(out, typ...)
	out = append(out, data...)
	crc := crc32.ChecksumIEEE(out[start:])
	out = append(out, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
	return out
}

// EncodePNGFast 生成「零压缩」PNG：IDAT 用 zlib stored block。
// 编码最快，但 162x132 固定要 64KB，保留给 -dump / 本地预览等离线用途。
func EncodePNGFast(frame []byte) []byte {
	raw := rgb565Rows(frame)
	z := make([]byte, 0, len(raw)+16)
	z = append(z, 0x78, 0x01)
	for off := 0; off < len(raw); {
		n := len(raw) - off
		if n > 65535 {
			n = 65535
		}
		if off+n == len(raw) {
			z = append(z, 1) // BFINAL=1, BTYPE=00
		} else {
			z = append(z, 0)
		}
		nlen := ^uint16(n)
		z = append(z, byte(n), byte(n>>8), byte(nlen), byte(nlen>>8))
		z = append(z, raw[off:off+n]...)
		off += n
	}
	sum := adler32.Checksum(raw)
	z = append(z, byte(sum>>24), byte(sum>>16), byte(sum>>8), byte(sum))
	return pngFromIDAT(z)
}

// EncodePNGLight 生成轻压缩 PNG：flate.BestSpeed 只做快速 LZ77 + Huffman，
// 不做 BestCompression 的多轮匹配。时钟画面大面积纯色，64KB 通常能压到 5~12KB，
// 单帧耗时约 1ms，且服务端按画面版本号缓存，同一帧不会重复编码。
//
// 这是给 Web 镜像用的默认编码器：既保住 M1.9 的 CPU 优化成果，
// 又把 wlan0 上持续的上行流量降一个数量级（WiFi/BT combo 芯片共用 2.4GHz）。
func EncodePNGLight(frame []byte) []byte {
	raw := rgb565Rows(frame)
	var z bytes.Buffer
	z.Grow(len(raw)/4 + 64)
	zw, err := zlib.NewWriterLevel(&z, flate.BestSpeed)
	if err != nil {
		return EncodePNGFast(frame)
	}
	if _, err = zw.Write(raw); err != nil {
		_ = zw.Close()
		return EncodePNGFast(frame)
	}
	if err = zw.Close(); err != nil {
		return EncodePNGFast(frame)
	}
	return pngFromIDAT(z.Bytes())
}
