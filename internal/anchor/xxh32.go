package anchor

import "encoding/binary"

// XXH32 primes from the xxHash specification.
const (
	prime32_1 = 2654435761
	prime32_2 = 2246822519
	prime32_3 = 3266489917
	prime32_4 = 668265263
	prime32_5 = 374761393
)

// Hash32 is XXH32 with the given seed, matching the reference implementation
// byte for byte. Anchors depend on it, so the algorithm is pinned: changing it
// silently invalidates every anchor served to a model.
func Hash32(data []byte, seed uint32) uint32 {
	if len(data) >= 16 {
		return hash32Bulk(data, seed)
	}

	acc := seed + prime32_5
	acc += uint32(len(data))
	acc = hash32Tail(acc, data)

	return hash32Avalanche(acc)
}

// hash32Bulk runs the four-lane path for inputs of at least 16 bytes.
func hash32Bulk(data []byte, seed uint32) uint32 {
	lane1 := seed + prime32_1 + prime32_2
	lane2 := seed + prime32_2
	lane3 := seed
	lane4 := seed - prime32_1

	for offset := 0; offset+16 <= len(data); offset += 16 {
		lane1 = round32(lane1, le32(data[offset:]))
		lane2 = round32(lane2, le32(data[offset+4:]))
		lane3 = round32(lane3, le32(data[offset+8:]))
		lane4 = round32(lane4, le32(data[offset+12:]))
	}

	acc := rol32(lane1, 1) + rol32(lane2, 7) + rol32(lane3, 12) + rol32(lane4, 18)
	acc += uint32(len(data))

	return hash32Avalanche(hash32Tail(acc, data[len(data)-len(data)%16:]))
}

// round32 advances one lane by a 32-bit input word.
func round32(acc, input uint32) uint32 {
	acc += input * prime32_2
	acc = rol32(acc, 13)
	return acc * prime32_1
}

// hash32Tail consumes the bytes left after the lane loop.
func hash32Tail(acc uint32, tail []byte) uint32 {
	for len(tail) >= 4 {
		acc += le32(tail) * prime32_3
		acc = rol32(acc, 17) * prime32_4
		tail = tail[4:]
	}
	for _, b := range tail {
		acc += uint32(b) * prime32_5
		acc = rol32(acc, 11) * prime32_1
	}
	return acc
}

// hash32Avalanche is the final mixing step of XXH32.
func hash32Avalanche(acc uint32) uint32 {
	acc ^= acc >> 15
	acc *= prime32_2
	acc ^= acc >> 13
	acc *= prime32_3
	return acc ^ (acc >> 16)
}

func rol32(value uint32, shift uint) uint32 {
	return value<<shift | value>>(32-shift)
}

func le32(data []byte) uint32 {
	return binary.LittleEndian.Uint32(data)
}
