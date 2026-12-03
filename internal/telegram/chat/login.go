package chat

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/term"

	"study-agent/internal/config"
)

type terminalAuth struct {
	auth.UserAuthenticator // Provides the default refusal to register a new account.
	input                  *os.File
	reader                 *bufio.Reader
	output                 io.Writer
}

func (a terminalAuth) Phone(context.Context) (string, error) {
	fmt.Fprint(a.output, "Номер Telegram с кодом страны: ")
	line, err := a.reader.ReadString('\n')
	return strings.TrimSpace(line), err
}

func (a terminalAuth) Code(context.Context, *tg.AuthSentCode) (string, error) {
	return a.secret("Код входа из Telegram: ")
}

func (a terminalAuth) Password(context.Context) (string, error) {
	return a.secret("Пароль двухэтапной проверки Telegram: ")
}

func (a terminalAuth) secret(prompt string) (string, error) {
	fmt.Fprint(a.output, prompt)
	value, err := term.ReadPassword(int(a.input.Fd()))
	fmt.Fprintln(a.output)
	return string(value), err
}

func Login(ctx context.Context, cfg config.Chat, input *os.File, output io.Writer) error {
	if err := cfg.ValidateLogin(); err != nil {
		return err
	}
	if !term.IsTerminal(int(input.Fd())) {
		return errors.New("run -chat-login from an interactive terminal")
	}
	client := newClient(cfg)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	err := client.Run(ctx, func(ctx context.Context) error {
		interactive := terminalAuth{
			UserAuthenticator: auth.Constant("", "", nil),
			input:             input, reader: bufio.NewReader(input), output: output,
		}
		if err := client.Auth().IfNecessary(ctx, auth.NewFlow(interactive, auth.SendCodeOptions{})); err != nil {
			return err
		}
		status, err := client.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if status.User == nil || status.User.Bot {
			return errUnauthorized
		}
		fmt.Fprintf(output, "AGENT_CHAT_OWNER_ID=%d\nВыбери одну тестовую группу для AGENT_CHAT_ID:\n", status.User.ID)
		list := dialogs.NewQueryBuilder(client.API()).GetDialogs().Iter()
		for list.Next(ctx) {
			if group, ok := dialogGroup(list.Value()); ok {
				fmt.Fprintf(output, "%d\t%q\n", group.id, group.title)
			}
		}
		return list.Err()
	})
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errUnauthorized) {
		return err
	}
	if rpc, ok := tgerr.As(err); ok {
		return fmt.Errorf("Telegram login failed (%s)", rpc.Type)
	}
	if err != nil {
		return errors.New("Telegram login failed; check the API credentials, connection and session file")
	}
	return nil
}
