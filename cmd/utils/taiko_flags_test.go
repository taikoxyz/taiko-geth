package utils

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/urfave/cli/v2"
)

func TestTaikoDevnetForkFlags(t *testing.T) {
	defer func(unzen uint64) { core.DevnetUnzenTime, core.DevnetEtnaTime = unzen, nil }(core.DevnetUnzenTime)

	at := func(time uint64) *uint64 { return &time }
	for _, tt := range []struct {
		args string
		etna *uint64
		err  string // empty if the flags are valid
	}{
		{"--networkid=167001", nil, ""},
		{"--networkid=167001 --taiko.devnet-unzen-time=7", nil, ""},
		{"--networkid=167001 --taiko.devnet-etna-time=0", at(0), ""},
		{"--networkid=167001 --taiko.devnet-etna-time=9", at(9), ""},
		{"--networkid=167001 --taiko.devnet-unzen-time=0 --taiko.devnet-etna-time=9", at(9), ""},
		{"--networkid=167001 --taiko.devnet-unzen-time=7 --taiko.devnet-etna-time=9", nil, "cannot be combined"},
		{"--networkid=167000 --taiko.devnet-etna-time=9", nil, "requires the Taiko internal devnet"},
		{"--networkid=167013 --taiko.devnet-etna-time=9", nil, "requires the Taiko internal devnet"},
	} {
		core.DevnetEtnaTime = nil
		app := &cli.App{
			Flags: []cli.Flag{NetworkIdFlag, &TaikoDevnetUnzenTimeFlag, &TaikoDevnetEtnaTimeFlag},
			Action: func(ctx *cli.Context) error {
				config := new(ethconfig.Config)
				if err := setTaikoGenesis(ctx, config); err != nil {
					return err
				}
				if have := config.Genesis.Config.EtnaTime; (have == nil) != (tt.etna == nil) || have != nil && *have != *tt.etna {
					t.Errorf("%s: Etna time %v, want %v", tt.args, have, tt.etna)
				}
				return nil
			},
		}
		err := app.Run(append([]string{"geth"}, strings.Fields(tt.args)...))
		if tt.err == "" && err != nil || tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)) {
			t.Errorf("%s: error %v, want %q", tt.args, err, tt.err)
		}
	}
}
