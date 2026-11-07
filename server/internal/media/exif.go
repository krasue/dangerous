package media

import "encoding/binary"

// JPEG 的 EXIF Orientation 读取。
//
// 用途只有一个：判断这张 JPEG 能不能原样放行。服务端在 DecodeAutoOrient 里
// 会做「解码 → 旋正 → 重编码」，这对需要旋正的图是必要的，但对前端已经压好、
// 且不带旋转标记的图纯粹是损耗——实测 900KB 的成品被重编码成 1.19MB，
// 存储和每次下发都白白多三成。所以先读 Orientation：等于 1（或不带该标签）
// 才允许透传。
//
// 解析范围刻意做得很小：只找 APP1 里的 IFD0 tag 0x0112，不认其它 EXIF 字段。
// 任何解析异常都返回 ok=false，调用方据此退回「解码重编码」这条稳的路。
func jpegOrientation(data []byte) (int, bool) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1, false
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xFF {
			return 1, false
		}
		marker := data[i+1]
		// 无载荷标记：SOI / TEM / RSTn。
		if marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			i += 2
			continue
		}
		// SOS 之后是熵编码数据，不再有元信息段；走到这里说明整条元信息链
		// 完整遍历完、且没有 EXIF —— 视为 Orientation=1。
		if marker == 0xDA || marker == 0xD9 {
			return 1, true
		}
		if i+4 > len(data) {
			return 1, false
		}
		segLen := int(data[i+2])<<8 | int(data[i+3])
		if segLen < 2 || i+2+segLen > len(data) {
			return 1, false
		}
		body := data[i+4 : i+2+segLen]
		if marker == 0xE1 && len(body) >= 6 && string(body[:6]) == "Exif\x00\x00" {
			return tiffOrientation(body[6:])
		}
		i += 2 + segLen
	}
	// 循环耗尽说明既没走到 SOS/EOI、也没找到 EXIF：数据被截断或畸形，
	// 不能据此断定「无需旋正」，交给调用方走解码重编码这条稳路。
	return 1, false
}

// tiffOrientation 在 EXIF 的 TIFF 结构里查找 IFD0 的 0x0112 标签。
func tiffOrientation(t []byte) (int, bool) {
	if len(t) < 8 {
		return 1, false
	}
	var order binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1, false
	}
	if order.Uint16(t[2:4]) != 42 {
		return 1, false
	}
	off := int(order.Uint32(t[4:8]))
	if off < 8 || off+2 > len(t) {
		return 1, false
	}
	count := int(order.Uint16(t[off : off+2]))
	for i := 0; i < count; i++ {
		e := off + 2 + i*12
		if e+12 > len(t) {
			return 1, false
		}
		if order.Uint16(t[e:e+2]) != 0x0112 {
			continue
		}
		// type 应为 SHORT(3)、count 为 1，取值是 value 前两个字节。
		if order.Uint16(t[e+2:e+4]) != 3 {
			return 1, false
		}
		v := int(order.Uint16(t[e+8 : e+10]))
		if v < 1 || v > 8 {
			return 1, false
		}
		return v, true
	}
	// 有合法 IFD 但没有 Orientation 标签：等价于 1。
	return 1, true
}
