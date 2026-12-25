package utils

import (
	"fmt"
	"os"

	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/eth"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/urfave/cli/v2"
)

var (
	TaikoFlag = cli.BoolFlag{
		Name:  "taiko",
		Usage: "Taiko network",
	}
	TaikoDevnetUnzenTimeFlag = cli.Uint64Flag{
		Name:    "taiko.devnet-unzen-time",
		Usage:   "Override Unzen fork time for Taiko internal devnet (timestamp)",
		Value:   0,
		EnvVars: []string{"TAIKO_DEVNET_UNZEN_TIME"},
	}
	TaikoDevnetEtnaTimeFlag = cli.Uint64Flag{
		Name:    "taiko.devnet-etna-time",
		Usage:   "Schedule the Etna fork on the Taiko internal devnet (timestamp, 0 = at genesis; unscheduled if omitted)",
		EnvVars: []string{"TAIKO_DEVNET_ETNA_TIME"},
	}
)

// setTaikoGenesis selects the built-in Taiko genesis for the network ID, with
// the devnet fork times from the command line.
func setTaikoGenesis(ctx *cli.Context, cfg *ethconfig.Config) error {
	networkID := cfg.NetworkId
	if ctx.IsSet(NetworkIdFlag.Name) {
		networkID = ctx.Uint64(NetworkIdFlag.Name)
	}
	core.DevnetUnzenTime = ctx.Uint64(TaikoDevnetUnzenTimeFlag.Name)
	if ctx.IsSet(TaikoDevnetEtnaTimeFlag.Name) {
		switch networkID {
		case params.TaikoMainnetNetworkID.Uint64(), params.TaikoHoodiNetworkID.Uint64():
			return fmt.Errorf("--%s requires the Taiko internal devnet, not network %d", TaikoDevnetEtnaTimeFlag.Name, networkID)
		}
		if core.DevnetUnzenTime != 0 {
			return fmt.Errorf("--%s and --%s cannot be combined", TaikoDevnetUnzenTimeFlag.Name, TaikoDevnetEtnaTimeFlag.Name)
		}
		etnaTime := ctx.Uint64(TaikoDevnetEtnaTimeFlag.Name)
		core.DevnetEtnaTime = &etnaTime
	}
	cfg.Genesis = core.TaikoGenesisBlock(networkID)
	return nil
}

// RegisterTaikoAPIs initializes and registers the Taiko RPC APIs.
func RegisterTaikoAPIs(stack *node.Node, cfg *ethconfig.Config, backend *eth.Ethereum) {
	if os.Getenv("TAIKO_TEST") != "" {
		return
	}
	// Add methods under "taiko_" RPC namespace to the available APIs list
	stack.RegisterAPIs([]rpc.API{
		{
			Namespace: "taiko",
			Service:   eth.NewTaikoAPIBackend(backend),
			Public:    true,
		},
		{
			Namespace:     "taikoAuth",
			Service:       eth.NewTaikoAuthAPIBackend(backend),
			Authenticated: true,
		},
	})
}
