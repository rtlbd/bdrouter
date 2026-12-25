package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/database"
	"github.com/rtlbd/bdrouter/apps/core/internal/staff"
)

const staffUsage = `Usage: bdrouter staff <command>

Commands:
  create -email E -role R   make a staff user; R is owner, finance, support, catalog or readonly
  reset-password -email E   set a new password, end the sessions, lift the lock after wrong codes
  reset-totp -email E       the same, and remove the second factor and the recovery codes
  rotate-totp-keys          seal the stored TOTP secrets with the current keys; can be repeated

The commands print a generated password once, alone on standard output, and all else on standard error.
`

// staffCommand is the operator command line for staff accounts. Whoever can run it has access to
// the deployment, and every use is in the audit log.
func staffCommand(ctx context.Context, env environment, args []string) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(env.stderr, staffUsage)
		return errors.New("a command is missing")
	}
	command, args := args[0], args[1:]
	switch command {
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(env.stdout, staffUsage)
		return nil
	case "create":
		email, role, err := staffFlags(command, args, true)
		if err != nil {
			return err
		}
		return withOperator(ctx, env, func(o *staff.Operator) error {
			password, err := o.Create(ctx, email, staff.Role(role))
			if err != nil {
				return err
			}
			return showPassword(env, password, "The staff user exists. The password is on standard output; the second factor is set up with the first login.")
		})
	case "reset-password":
		email, _, err := staffFlags(command, args, false)
		if err != nil {
			return err
		}
		return withOperator(ctx, env, func(o *staff.Operator) error {
			password, err := o.ResetPassword(ctx, email)
			if err != nil {
				return err
			}
			return showPassword(env, password, "The password is reset and every session has ended. The new password is on standard output.")
		})
	case "reset-totp":
		email, _, err := staffFlags(command, args, false)
		if err != nil {
			return err
		}
		return withOperator(ctx, env, func(o *staff.Operator) error {
			password, err := o.ResetTOTP(ctx, email)
			if err != nil {
				return err
			}
			return showPassword(env, password, "The second factor is removed, the password is reset, and every session has ended. "+
				"The new password is on standard output; a new factor is set up with the next login.")
		})
	case "rotate-totp-keys":
		if len(args) > 0 {
			return errors.New("rotate-totp-keys takes no arguments")
		}
		return rotateTOTPKeys(ctx, env)
	default:
		_, _ = fmt.Fprint(env.stderr, staffUsage)
		return fmt.Errorf("unknown command %q", command)
	}
}

func staffFlags(command string, args []string, withRole bool) (email, role string, _ error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard) // the error says it, and the caller prints it
	flags.StringVar(&email, "email", "", "the address of the staff user")
	if withRole {
		flags.StringVar(&role, "role", "", "the role of the staff user")
	}
	if err := flags.Parse(args); err != nil {
		return "", "", fmt.Errorf("%s: %w", command, err)
	}
	switch {
	case flags.NArg() > 0:
		return "", "", fmt.Errorf("%s: unexpected argument %q", command, flags.Arg(0))
	case email == "":
		return "", "", fmt.Errorf("%s: -email is required", command)
	case withRole && role == "":
		return "", "", fmt.Errorf("%s: -role is required", command)
	}
	return email, role, nil
}

func withOperator(ctx context.Context, env environment, work func(*staff.Operator) error) error {
	cfg, err := config.LoadStaff(env.getenv)
	if err != nil {
		return invalidConfiguration(err)
	}
	return operate(ctx, cfg.Database, work)
}

func operate(ctx context.Context, db config.Database, work func(*staff.Operator) error) error {
	pool, err := database.OpenPool(ctx, db)
	if err != nil {
		return err
	}
	defer pool.Close()
	return work(staff.NewOperator(pool, newPasswords()))
}

// showPassword prints the password alone on standard output, so that it can be piped to where it
// is kept. If that fails, the password is lost, and reset-password makes another one.
func showPassword(env environment, password, note string) error {
	if _, err := fmt.Fprintln(env.stdout, password); err != nil {
		return fmt.Errorf("the change is made, but its password could not be shown; run reset-password: %w", err)
	}
	_, _ = fmt.Fprintln(env.stderr, note)
	return nil
}

func rotateTOTPKeys(ctx context.Context, env environment) error {
	cfg, err := config.LoadRotateTOTP(env.getenv)
	if err != nil {
		return invalidConfiguration(err)
	}
	customerPool, err := database.OpenPool(ctx, cfg.Customers)
	if err != nil {
		return err
	}
	defer customerPool.Close()
	return operate(ctx, cfg.Database, func(o *staff.Operator) error {
		staffUsers, customers, err := o.RotateTOTPKeys(ctx, customerPool, cfg.StaffKeys, cfg.CustomerKeys)
		// Also after an error: what was sealed again stays so.
		_, _ = fmt.Fprintf(env.stderr, "Sealed again: %d secrets of staff, %d of customers.\n", staffUsers, customers)
		return err
	})
}
