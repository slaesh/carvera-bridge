package protocol

// CRC16CCITT computes the exact CRC-16/CCITT (poly 0x1021, init 0x0000) used by
// Makera binary frames (verified against Carvera_Controller/protocols/framing.py).
func CRC16CCITT(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if (crc & 0x8000) != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
