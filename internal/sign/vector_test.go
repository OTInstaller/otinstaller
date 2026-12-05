package sign

// Made with minisign 0.12 and a throwaway key:
//
//	minisign -G -W -p vec.pub -s vec.key
//	minisign -S -l -s vec.key -m message.txt -t "ot test vector"
const (
	minisignPublicKey = "untrusted comment: minisign public key 74A6E507E0F140EF\n" +
		"RWTvQPHgB+WmdO63rTZKMpZUGlxmk+hTaZZuqyzh6tjyPHvSneCaRDHJ\n"
	minisignMessage   = "abc123  ot_1.0.0_linux_amd64.tar.gz\n"
	minisignSignature = "untrusted comment: signature from minisign secret key\n" +
		"RWTvQPHgB+WmdLtbXX3+jNpVUGNG+B3Z+M81xyTEAp5hitqadHsO/FfGOYaDaCfhLbMrDO7BOBX3bv3LX5dhiLlxOl+E3VKqdwc=\n" +
		"trusted comment: ot test vector\n" +
		"uB8gYCNyAWNTL8M5OhL7tcT4jr03U5CUd1MnzsIccMeX18zl//VvM8t21ihBCQj7NjBDshrZzs+rCEkMgCNUDg==\n"
)
