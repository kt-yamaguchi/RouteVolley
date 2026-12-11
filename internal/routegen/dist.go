package routegen

// Built-in prefix length distributions for the "internet distribution"
// method of route injection (design ch.17). Keep the tables in this file
// so they can be replaced in one place; update the source and date with
// the numbers.

// DistIPv4 is the number of routes per prefix length in the IPv4 table.
// Source: APNIC weekly routing table report, as of 2026-09-12.
var DistIPv4 = map[int]int{
	8: 16, 9: 14, 10: 39, 11: 97, 12: 299, 13: 590, 14: 1191, 15: 2140,
	16: 13785, 17: 8385, 18: 13415, 19: 25785, 20: 46901, 21: 54139,
	22: 113974, 23: 111250, 24: 683279, 25: 701,
}

// DistIPv6 is the number of routes per prefix length in the IPv6 table.
// Source: APNIC weekly routing table report, as of 2025-12-28.
var DistIPv6 = map[int]int{
	16: 1, 19: 1, 20: 14, 21: 3, 22: 6, 23: 6, 24: 39, 25: 11, 26: 19,
	27: 18, 28: 152, 29: 5265, 30: 821, 31: 344, 32: 26542, 33: 5030,
	34: 5037, 35: 1819, 36: 9291, 37: 1327, 38: 2569, 39: 1786, 40: 24276,
	41: 1612, 42: 2975, 43: 1452, 44: 23884, 45: 3772, 46: 5641, 47: 8464,
	48: 105076, 49: 22, 50: 12, 51: 14, 52: 116, 53: 5, 54: 2, 56: 43,
	58: 3, 60: 1, 64: 456,
}
