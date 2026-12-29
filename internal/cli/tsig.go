package cli

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/tsigkey"
	"github.com/spf13/cobra"
)

// The API's name-prefix limit, checked before sending.
const maxTSIGNamePrefix = 255

func newTSIGCommand(options Options) *cobra.Command {
	tsig := &cobra.Command{Use: "tsig", Short: "Manage the deployment-wide TSIG mode (operator only)"}
	mode := &cobra.Command{Use: "mode", Short: "Show or switch managed TSIG mode"}
	show := &cobra.Command{
		Use: "show", Short: "Show the TSIG mode", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			config, client, err := onlineClient(cmd, options)
			if err != nil {
				return err
			}
			response, err := client.GetTSIGModeWithResponse(cmd.Context())
			if err != nil {
				return transportFailure("show TSIG mode", err)
			}
			return emitExpected(cmd, config, "show TSIG mode", response, http.StatusOK, response.JSON200)
		},
	}
	mode.AddCommand(show)
	for _, enable := range []bool{true, false} {
		use, short, operation := "disable", "Turn managed TSIG mode off", "disable TSIG mode"
		if enable {
			use, short, operation = "enable", "Turn managed TSIG mode on", "enable TSIG mode"
		}
		command := &cobra.Command{
			Use: use, Short: short, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				if err := requireConfirmation(cmd); err != nil {
					return err
				}
				config, client, err := onlineClient(cmd, options)
				if err != nil {
					return err
				}
				if enable {
					response, err := client.EnableTSIGModeWithResponse(cmd.Context())
					if err != nil {
						return transportFailure(operation, err)
					}
					return emitExpected(cmd, config, operation, response, http.StatusOK, response.JSON200)
				}
				response, err := client.DisableTSIGModeWithResponse(cmd.Context())
				if err != nil {
					return transportFailure(operation, err)
				}
				return emitExpected(cmd, config, operation, response, http.StatusOK, response.JSON200)
			},
		}
		addConfirmationFlag(command)
		mode.AddCommand(command)
	}
	tsig.AddCommand(mode)
	return tsig
}

func newTSIGKeysCommand(options Options) *cobra.Command {
	keys := &cobra.Command{Use: "tsig-keys", Short: "Manage TSIG keys in managed TSIG mode (operator only)"}
	keys.PersistentFlags().String("server", "localhost", "PowerDNS server ID")

	list := &cobra.Command{
		Use: "list", Short: "List managed and unmanaged TSIG keys", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			limit, cursor, err := pageFlags(cmd)
			if err != nil {
				return err
			}
			prefix, err := valueFlag(cmd, "name-prefix")
			if err != nil {
				return err
			}
			if prefix != nil && utf8.RuneCountInString(*prefix) > maxTSIGNamePrefix {
				return invocationFailure(fmt.Errorf("--name-prefix must be at most %d characters", maxTSIGNamePrefix))
			}
			server, err := tsigServerID(cmd)
			if err != nil {
				return err
			}
			config, client, err := onlineClient(cmd, options)
			if err != nil {
				return err
			}
			response, err := client.ListTSIGKeyDescriptionsWithResponse(cmd.Context(), server, &api.ListTSIGKeyDescriptionsParams{Limit: limit, Cursor: cursor, NamePrefix: prefix})
			if err != nil {
				return transportFailure("list TSIG keys", err)
			}
			return emitExpected(cmd, config, "list TSIG keys", response, http.StatusOK, response.JSON200)
		},
	}
	addPageFlags(list)
	list.Flags().String("name-prefix", "", "Filter by literal, case-insensitive key-name prefix")

	create := &cobra.Command{
		Use: "create", Short: "Create a managed TSIG key and print its secret", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name, err := cmd.Flags().GetString("name")
			if err != nil {
				return invocationFailure(fmt.Errorf("read --name: %w", err))
			}
			if !tsigkey.ValidName(name) {
				return invocationFailure(fmt.Errorf("--name must be dot-separated labels of letters, digits, hyphens, and underscores"))
			}
			description, err := tsigDescriptionFlag(cmd)
			if err != nil {
				return err
			}
			algorithm, err := cmd.Flags().GetString("algorithm")
			if err != nil {
				return invocationFailure(fmt.Errorf("read --algorithm: %w", err))
			}
			apiAlgorithm := api.TSIGKeyAlgorithm(algorithm)
			if !apiAlgorithm.Valid() {
				return invocationFailure(fmt.Errorf("--algorithm must be %s, %s, or %s", api.HmacSha256, api.HmacSha384, api.HmacSha512))
			}
			secret, err := tsigSecretFlag(cmd)
			if err != nil {
				return err
			}
			server, err := tsigServerID(cmd)
			if err != nil {
				return err
			}
			config, client, err := onlineClient(cmd, options)
			if err != nil {
				return err
			}
			body := api.TSIGKeyCreate{Name: name, Algorithm: &apiAlgorithm, Description: description, Secret: secret}
			response, err := client.CreateDescribedTSIGKeyWithResponse(cmd.Context(), server, body)
			if err != nil {
				return transportFailure("create TSIG key", err)
			}
			return emitExpected(cmd, config, "create TSIG key", response, http.StatusCreated, response.JSON201)
		},
	}
	create.Flags().String("name", "", "DNS key name (required)")
	create.Flags().String("algorithm", string(api.HmacSha256), "TSIG algorithm: hmac-sha256, hmac-sha384, or hmac-sha512")
	create.Flags().String("description", "", "Key description, 1..1024 characters without NUL (required)")
	create.Flags().String("secret-file", "", "Base64 secret file; conflicts with DANS_TSIG_SECRET")

	drift := &cobra.Command{
		Use: "drift", Short: "Compare managed keys with PowerDNS", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			server, err := tsigServerID(cmd)
			if err != nil {
				return err
			}
			config, client, err := onlineClient(cmd, options)
			if err != nil {
				return err
			}
			response, err := client.GetTSIGKeyDriftWithResponse(cmd.Context(), server)
			if err != nil {
				return transportFailure("read TSIG key drift", err)
			}
			return emitExpected(cmd, config, "read TSIG key drift", response, http.StatusOK, response.JSON200)
		},
	}

	resync := &cobra.Command{
		Use: "resync", Short: "Push managed keys and attachments that differ from PowerDNS", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireConfirmation(cmd); err != nil {
				return err
			}
			server, err := tsigServerID(cmd)
			if err != nil {
				return err
			}
			config, client, err := onlineClient(cmd, options)
			if err != nil {
				return err
			}
			response, err := client.ResyncTSIGKeysWithResponse(cmd.Context(), server)
			if err != nil {
				return transportFailure("resync TSIG keys", err)
			}
			return emitResync(cmd, config, "resync TSIG keys", response, response.JSON200, map[int]*api.TSIGResyncResult{
				http.StatusConflict: response.JSON409, http.StatusBadGateway: response.JSON502,
				http.StatusServiceUnavailable: response.JSON503, http.StatusGatewayTimeout: response.JSON504,
			})
		},
	}
	addConfirmationFlag(resync)

	keys.AddCommand(list, create, drift, resync)
	for _, operation := range []string{"get", "describe", "reveal", "rotate", "usage", "delete"} {
		command := &cobra.Command{
			Use: operation + " KEY_ID", Short: operation + " a TSIG key", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return runTSIGKeyCommand(cmd, options, args[0], operation)
			},
		}
		switch operation {
		case "describe":
			command.Short = "Set a managed key's description"
			command.Flags().String("description", "", "Key description, 1..1024 characters without NUL (required)")
		case "delete":
			command.Short = "Detach a TSIG key from every zone, then delete it"
			addConfirmationFlag(command)
		case "rotate":
			command.Short = "Replace a managed key's secret and print the new secret"
			command.Flags().String("secret-file", "", "Base64 secret file; conflicts with DANS_TSIG_SECRET")
			addConfirmationFlag(command)
		case "reveal":
			command.Short = "Explicitly reveal a managed key's secret (audited)"
		case "usage":
			command.Short = "List zones referencing a TSIG key"
		case "get":
			command.Short = "Get a TSIG key without its secret"
		}
		keys.AddCommand(command)
	}
	return keys
}

func runTSIGKeyCommand(cmd *cobra.Command, options Options, key, operation string) error {
	var description string
	var secret *string
	var err error
	switch operation {
	case "delete":
		if err := requireConfirmation(cmd); err != nil {
			return err
		}
	case "rotate":
		if err := requireConfirmation(cmd); err != nil {
			return err
		}
		if secret, err = tsigSecretFlag(cmd); err != nil {
			return err
		}
	case "describe":
		if description, err = tsigDescriptionFlag(cmd); err != nil {
			return err
		}
	}
	id, err := checkedTSIGKeyID(key)
	if err != nil {
		return err
	}
	server, err := tsigServerID(cmd)
	if err != nil {
		return err
	}
	config, client, err := onlineClient(cmd, options)
	if err != nil {
		return err
	}
	switch operation {
	case "get":
		response, err := client.GetDescribedTSIGKeyWithResponse(cmd.Context(), server, id)
		if err != nil {
			return transportFailure("get TSIG key", err)
		}
		return emitExpected(cmd, config, "get TSIG key", response, http.StatusOK, response.JSON200)
	case "reveal":
		response, err := client.RevealTSIGKeySecretWithResponse(cmd.Context(), server, id)
		if err != nil {
			return transportFailure("reveal TSIG key", err)
		}
		return emitExpected(cmd, config, "reveal TSIG key", response, http.StatusOK, response.JSON200)
	case "rotate":
		response, err := client.RotateTSIGKeyWithResponse(cmd.Context(), server, id, api.TSIGKeyRotate{Secret: secret})
		if err != nil {
			return transportFailure("rotate TSIG key", err)
		}
		return emitExpected(cmd, config, "rotate TSIG key", response, http.StatusOK, response.JSON200)
	case "usage":
		response, err := client.GetTSIGKeyUsageWithResponse(cmd.Context(), server, id)
		if err != nil {
			return transportFailure("get TSIG key usage", err)
		}
		return emitExpected(cmd, config, "get TSIG key usage", response, http.StatusOK, response.JSON200)
	case "describe":
		response, err := client.PutTSIGKeyDescriptionWithResponse(cmd.Context(), server, id, api.TSIGKeyDescriptionUpdate{Description: description})
		if err != nil {
			return transportFailure("describe TSIG key", err)
		}
		return emitExpected(cmd, config, "describe TSIG key", response, http.StatusOK, response.JSON200)
	case "delete":
		response, err := client.DeleteDescribedTSIGKeyWithResponse(cmd.Context(), server, id)
		if err != nil {
			return transportFailure("delete TSIG key", err)
		}
		// Only a deletion that stopped after progress carries detached and
		// failed zones; other errors at these statuses use the usual body.
		failure := map[int]*api.TSIGKeyDeleteFailed{
			http.StatusConflict: response.JSON409, http.StatusBadGateway: response.JSON502,
			http.StatusServiceUnavailable: response.JSON503, http.StatusGatewayTimeout: response.JSON504,
		}[response.StatusCode()]
		if failure != nil && failure.Detached != nil && failure.Failed != nil {
			return runtimeFailure(fmt.Errorf("delete TSIG key: %s; detached zones: %s; failed zones: %s; %s",
				failure.Error, tsigZoneList(failure.Detached), tsigZoneList(failure.Failed), tsigDeleteOutcome(response.StatusCode(), failure.Failed)))
		}
		return emitExpected(cmd, config, "delete TSIG key", response, http.StatusOK, response.JSON200)
	default:
		return invocationFailure(fmt.Errorf("unknown TSIG operation"))
	}
}

// tsigDeleteOutcome states what a failed deletion left behind. A 504 leaves
// the failed step's outcome unknown, which is the key deletion itself when no
// zone failed.
func tsigDeleteOutcome(status int, failed []api.TSIGZoneReference) string {
	switch {
	case status != http.StatusGatewayTimeout:
		return "the key was not deleted"
	case len(failed) != 0:
		return "the key was not deleted, and whether the failed zone was detached is unknown; inspect live state before repeating the delete"
	}
	return "the outcome of the key deletion is unknown, so the key may or may not have been deleted; inspect live state before repeating the delete"
}

func tsigZoneList(zones []api.TSIGZoneReference) string {
	if len(zones) == 0 {
		return "none"
	}
	names := make([]string, len(zones))
	for i, zone := range zones {
		names[i] = fmt.Sprintf("%q (ID %q)", zone.Name, zone.Id)
	}
	return strings.Join(names, ", ")
}

// emitResync prints the result of a full or partial resync; a partial one,
// given by status, also fails the command.
func emitResync(cmd *cobra.Command, config Config, operation string, response apiResponse, ok *api.TSIGResyncResult, partials map[int]*api.TSIGResyncResult) error {
	partial := partials[response.StatusCode()]
	// Errors before any push use the usual body, which has no applied list.
	if partial == nil || partial.Applied == nil || partial.Failed == nil {
		return emitExpected(cmd, config, operation, response, http.StatusOK, ok)
	}
	if err := emitAPIResult(cmd, config, *partial); err != nil {
		return err
	}
	detail := "resync stopped"
	if text, err := partial.Error.Get(); err == nil && text != "" {
		detail = text
	}
	return runtimeFailure(fmt.Errorf("%s: %s; applied %d item(s), failed %d", operation, detail, len(partial.Applied), len(partial.Failed)))
}

// tsigServerID accepts only localhost, the one PowerDNS server whose keys
// DANS manages.
func tsigServerID(cmd *cobra.Command) (string, error) {
	server, err := serverID(cmd)
	if err != nil {
		return "", err
	}
	if server != "localhost" {
		return "", invocationFailure(fmt.Errorf("--server must be localhost"))
	}
	return server, nil
}

func tsigDescriptionFlag(cmd *cobra.Command) (string, error) {
	value, err := cmd.Flags().GetString("description")
	if err != nil {
		return "", invocationFailure(fmt.Errorf("read --description: %w", err))
	}
	if !database.ValidTSIGKeyDescription(value) {
		return "", invocationFailure(fmt.Errorf("--description must contain 1..1024 UTF-8 characters and no NUL"))
	}
	return value, nil
}

// tsigSecretFlag reads an optional secret from DANS_TSIG_SECRET or
// --secret-file, never from a plain flag value.
func tsigSecretFlag(cmd *cobra.Command) (*string, error) {
	file, err := cmd.Flags().GetString("secret-file")
	if err != nil {
		return nil, invocationFailure(fmt.Errorf("read --secret-file: %w", err))
	}
	if cmd.Flags().Changed("secret-file") && file == "" {
		return nil, invocationFailure(fmt.Errorf("--secret-file must be non-empty"))
	}
	secret, err := loadTSIGSecret(file)
	if err != nil {
		return nil, invocationFailure(err)
	}
	// The secret is ASCII Base64, so its length in bytes is its length in
	// characters.
	if secret != nil && len(*secret) > database.MaxTSIGSecret {
		return nil, invocationFailure(fmt.Errorf("TSIG secret must be at most %d characters", database.MaxTSIGSecret))
	}
	return secret, nil
}

// checkedTSIGKeyID accepts a key ID as DANS lists it, with either hex case in
// its =XX escapes, or a plain key name, and returns the escaped ID DANS
// reports for that key.
func checkedTSIGKeyID(value string) (string, error) {
	name, err := tsigkey.DecodeID(value)
	if err != nil {
		return "", invocationFailure(fmt.Errorf("invalid TSIG key ID"))
	}
	return tsigkey.EncodeID(name), nil
}

func newZoneTransferKeysCommand(options Options) *cobra.Command {
	keys := &cobra.Command{Use: "transfer-keys", Short: "Manage live outbound transfer keys in managed TSIG mode (operator only)"}
	for _, operation := range []string{"list", "attach", "detach", "drift", "resync"} {
		use, count := operation+" ZONE_ID KEY_ID", 2
		if operation == "list" || operation == "drift" || operation == "resync" {
			use, count = operation+" ZONE_ID", 1
		}
		command := &cobra.Command{
			Use: use, Short: operation + " zone transfer keys", Args: cobra.ExactArgs(count),
			RunE: func(cmd *cobra.Command, args []string) error {
				if operation == "detach" || operation == "resync" {
					if err := requireConfirmation(cmd); err != nil {
						return err
					}
				}
				zone, err := checkedZoneID(args[0])
				if err != nil {
					return err
				}
				var id string
				if count == 2 {
					id, err = checkedTSIGKeyID(args[1])
					if err != nil {
						return err
					}
				}
				server, err := tsigServerID(cmd)
				if err != nil {
					return err
				}
				config, client, err := onlineClient(cmd, options)
				if err != nil {
					return err
				}
				switch operation {
				case "list":
					response, err := client.ListZoneTransferKeysWithResponse(cmd.Context(), server, zone)
					if err != nil {
						return transportFailure("list zone transfer keys", err)
					}
					return emitExpected(cmd, config, "list zone transfer keys", response, http.StatusOK, response.JSON200)
				case "attach":
					response, err := client.AttachZoneTransferKeyWithResponse(cmd.Context(), server, zone, id)
					if err != nil {
						return transportFailure("attach zone transfer key", err)
					}
					return emitExpected(cmd, config, "attach zone transfer key", response, http.StatusOK, response.JSON200)
				case "detach":
					response, err := client.DetachZoneTransferKeyWithResponse(cmd.Context(), server, zone, id)
					if err != nil {
						return transportFailure("detach zone transfer key", err)
					}
					return emitExpected(cmd, config, "detach zone transfer key", response, http.StatusOK, response.JSON200)
				case "drift":
					response, err := client.GetZoneTransferKeyDriftWithResponse(cmd.Context(), server, zone)
					if err != nil {
						return transportFailure("read zone transfer key drift", err)
					}
					return emitExpected(cmd, config, "read zone transfer key drift", response, http.StatusOK, response.JSON200)
				default:
					response, err := client.ResyncZoneTransferKeysWithResponse(cmd.Context(), server, zone)
					if err != nil {
						return transportFailure("resync zone transfer keys", err)
					}
					return emitResync(cmd, config, "resync zone transfer keys", response, response.JSON200, map[int]*api.TSIGResyncResult{
						http.StatusConflict: response.JSON409, http.StatusBadGateway: response.JSON502,
						http.StatusServiceUnavailable: response.JSON503, http.StatusGatewayTimeout: response.JSON504,
					})
				}
			},
		}
		switch operation {
		case "detach":
			addConfirmationFlag(command)
		case "resync":
			command.Short = "Restore managed attachments missing from a zone"
			addConfirmationFlag(command)
		case "drift":
			command.Short = "Compare a zone's managed attachments with PowerDNS"
		}
		keys.AddCommand(command)
	}
	return keys
}
