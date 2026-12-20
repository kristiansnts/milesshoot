package core

// LoadStore: pembuka store untuk tes (gagal = panik, supaya tes langsung berhenti).
func LoadStore(dataDir string) *Store {
	s, err := OpenStore(dataDir)
	if err != nil {
		panic(err)
	}
	return s
}
