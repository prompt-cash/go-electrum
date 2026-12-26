package electrum

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAddressToElectrumScriptHash(t *testing.T) {
	tests := []struct {
		address        string
		wantScriptHash string
	}{
		{
			address:        "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa",
			wantScriptHash: "8b01df4e368ea28f8dc0423bcf7a4923e3a12d307c875e47a0cfbf90b5c39161",
		},
		{
			address:        "34xp4vRoCGJym3xR7yCVPFHoCNxv4Twseo",
			wantScriptHash: "2375f2bbf7815e3cdc835074b052d65c9b2f101bab28d37250cc96b2ed9a6809",
		},
	}

	for _, tc := range tests {
		scriptHash, err := AddressToElectrumScriptHash(tc.address)
		require.NoError(t, err)
		assert.Equal(t, scriptHash, tc.wantScriptHash)
	}
}

// Every group below names one locking script, so all its spellings must give one script hash.
func TestAddressToElectrumScriptHashCashAddr(t *testing.T) {
	tests := []struct {
		name           string
		addresses      []string
		wantScriptHash string // from Fulcrum's blockchain.address.get_scripthash
	}{
		{
			// Legacy and CashAddr pair from the CashAddr specification.
			name: "P2PKH",
			addresses: []string{
				"1BpEi6DfDAUFd7GtittLSdBeYJvcoaVggu",
				"bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a",
				"qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a",
				"BITCOINCASH:QPM2QSZNHKS23Z7629MMS6S4CWEF74VCWVY22GDX6A",
			},
			wantScriptHash: "71b6a00546326a622c2a484e88a81909706a0cce15009aa87fd9a6569ca84c93",
		},
		{
			// Legacy and CashAddr pair from the CashAddr specification.
			name: "P2SH",
			addresses: []string{
				"3CWFddi6m4ndiGyKqzYvsFYagqDLPVMTzC",
				"bitcoincash:ppm2qsznhks23z7629mms6s4cwef74vcwvn0h829pq",
			},
			wantScriptHash: "5a55e5e0a3b78433b0a3337817a83ef604b53dc73e792aa33f43fa7966cb76be",
		},
		{
			// Test vectors from the CashTokens specification.
			name: "token-aware P2PKH",
			addresses: []string{
				"bitcoincash:qr7fzmep8g7h7ymfxy74lgc0v950j3r2959lhtxxsl",
				"bitcoincash:zr7fzmep8g7h7ymfxy74lgc0v950j3r295z4y4gq0v",
				"zr7fzmep8g7h7ymfxy74lgc0v950j3r295z4y4gq0v",
			},
			wantScriptHash: "0c71fbb31bb71cb7c6435814d261a6926647c21ea7ad2ef819514098d35d261f",
		},
		{
			// Test vectors from the CashTokens specification.
			name: "token-aware P2SH",
			addresses: []string{
				"bitcoincash:ppawqn2h74a4t50phuza84kdp3794pq3ccvm92p8sh",
				"bitcoincash:rpawqn2h74a4t50phuza84kdp3794pq3cct3k50p0y",
			},
			wantScriptHash: "ef21be16c36078e7bd73fe816e9b84b809f8e9227f5b4a7c4df20c9b8cab3334",
		},
		{
			// Test vectors from the CashTokens specification.
			name: "token-aware P2SH32",
			addresses: []string{
				"bitcoincash:pvqqqqqqqqqqqqqqqqqqqqqqzg69v7ysqqqqqqqqqqqqqqqqqqqqqpkp7fqn0",
				"bitcoincash:rvqqqqqqqqqqqqqqqqqqqqqqzg69v7ysqqqqqqqqqqqqqqqqqqqqqn9alsp2y",
			},
			wantScriptHash: "75121af21e36b42dbb3796404d18eac3770c334d3d886b67dedf9416b2d6c320",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, address := range tc.addresses {
				scriptHash, err := AddressToElectrumScriptHash(address)
				require.NoError(t, err, address)
				assert.Equal(t, tc.wantScriptHash, scriptHash, address)
			}
		})
	}
}

func TestAddressToElectrumScriptHashInvalid(t *testing.T) {
	tests := []struct {
		name    string
		address string
	}{
		{"empty", ""},
		// Valid Bitcoin addresses that do not exist on Bitcoin Cash.
		{"segwit P2WPKH", "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"},
		{"segwit P2WSH", "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3"},
		{"taproot", "bc1p0xlxvlhemja6c4dqv22uapctqupfhlxm9h8z3k2e72q4k9hcz7vqzk5jj0"},
		{"prefix only", "bitcoincash:"},
		{"shorter than its checksum", "bitcoincash:qpm2qsz"},
		{"one wrong character", "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6q"},
		{"one character missing", "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6"},
		{"one character extra", "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6aa"},
		{"character outside the alphabet", "bitcoincash:bpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a"},
		{"not ASCII", "bitcoincash:\u00fcpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a"},
		{"mixed case", "bitcoincash:Qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a"},
		{"double prefix", "bitcoincash:bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a"},
		{"mainnet address with the testnet prefix", "bchtest:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a"},
		// The checksum of these is valid.
		{"testnet", "bchtest:zr7fzmep8g7h7ymfxy74lgc0v950j3r295x8qj2hgs"},
		{"regtest", "bchreg:zr7fzmep8g7h7ymfxy74lgc0v950j3r295umknfytk"},
		{"invalid payload", "bitcoincash:qpzry9x8gf2tvdw0s3jn54khce6mua7lcw20ayyn"},
		{"P2PKH with a 24-byte hash", "bitcoincash:q9adhakpwzztepkpwp5z0dq62m6u5v5xtyj7j3h2ws4mr9g0"},
		{"padding that is not zero", "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwdhfnr59fu"},
		{"a whole character of padding", "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvq5xhgekz9"},
		{"checksum only", "bitcoincash:a5a8yrhz"},
		{"reserved version bit", "bitcoincash:spm2qsznhks23z7629mms6s4cwef74vcwv4glwxl5g"},
		{"unknown address type", "bitcoincash:ypm2qsznhks23z7629mms6s4cwef74vcwv279a32dj"},
		{"32-byte size with a 20-byte hash", "bitcoincash:pdm2qsznhks23z7629mms6s4cwef74vcwvzdcgrk0q"},
		{"20-byte size with a 32-byte hash", "bitcoincash:ppm2qsznhks23z7629mms6s4cwef74vcwdm2qsznhks23z7629mmsvwm6rqpd"},
		{"P2SH with a 19-byte hash", "bitcoincash:ppm2qsznhks23z7629mms6s4cwef74vcuplsvsvt"},
		{"P2SH with a 21-byte hash", "bitcoincash:ppm2qsznhks23z7629mms6s4cwef74vcwvqstzrqa7np"},
		{"P2PKH with a 32-byte hash", "bitcoincash:qvch8mmxy0rtfrlarg7ucrxxfzds5pamg73h7370aa87d80gyhqxq5nlegake"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scriptHash, err := AddressToElectrumScriptHash(tc.address)
			assert.Error(t, err)
			assert.Empty(t, scriptHash)
		})
	}
}
