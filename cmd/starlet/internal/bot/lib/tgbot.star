# © 2026 Ilya Mateyko. All rights reserved.
# Use of this source code is governed by the ISC
# license that can be found in the LICENSE.md file.

# vim: ft=starlark shiftwidth=4

"""Routes Telegram messages and commands in Starlark.

Minimal bot:

    load("@starlet//tg.star", "tg")
    load("@starlet//tgbot.star", "tgbot")

    bot = tgbot.new(allowed_chats=[config.owner_id])

    def start(message, args):
        tg.reply(message, "Hello!")

    bot.command("/start", "Start the bot.", start, allow_unauthorized=True)

    def handle(update):
        bot.handle(update)

    def on_load():
        bot.set_commands()

With `group_mode="addressed_only"`, non-command group messages are handled only
when they mention `@{config.bot_username}` or reply to the bot.
`bot.handle` accepts optional `before_message(message)`,
`forwarded_handler(message) -> bool`, and `fallback(message)` callbacks.
Command handlers receive `(message, args)`.
"""

load("@starlet//tg.star", "tg")


def _new(
    allowed_chats=None,
    group_mode="all",
    leave_unauthorized_groups=False,
    unauthorized_forward_to=None,
    unauthorized_forward_ack="",
    unauthorized_command_texts=None,
    unknown_command_text="Unknown command.",
    empty_args_text="This command requires arguments.",
    usage_text="Usage: {}",
):
    """Creates a Telegram bot router."""
    if allowed_chats == None:
        allowed_chats = []
    if unauthorized_command_texts == None:
        unauthorized_command_texts = {}

    commands = {}

    def command(
        name,
        description,
        action,
        allow_unauthorized=False,
        require_args=False,
        usage="",
    ):
        """Registers a bot command (for example `/start`)."""
        if not name.startswith("/"):
            fail("command name must start with /")
        commands[name] = struct(
            name=name,
            description=description,
            action=action,
            allow_unauthorized=allow_unauthorized,
            require_args=require_args,
            usage=usage,
        )

    def handle(update, fallback=None, before_message=None, forwarded_handler=None):
        """Routes a Telegram update dictionary."""
        if "message" in update:
            return handle_message(
                update["message"],
                fallback=fallback,
                before_message=before_message,
                forwarded_handler=forwarded_handler,
            )

        if "my_chat_member" in update and leave_unauthorized_groups:
            chat = update["my_chat_member"].get("chat")
            status = (
                update["my_chat_member"].get("new_chat_member", {}).get("status", "")
            )
            if (
                chat != None
                and chat.get("type") in ("group", "supergroup")
                and status in ("member", "administrator")
                and not is_allowed_chat(chat["id"])
            ):
                print("left unauthorized group chat %s" % chat["id"])
                tg.leave_chat(chat["id"])
                return True

        print("unknown update: ", repr(update))

    def handle_message(
        message, fallback=None, before_message=None, forwarded_handler=None
    ):
        """Handles a Telegram message."""
        chat_id = tg.chat_id(message)

        if (
            leave_unauthorized_groups
            and _is_group_chat(message)
            and not is_allowed_chat(chat_id)
        ):
            print("left unauthorized group chat %s" % chat_id)
            tg.leave_chat(chat_id)
            return True

        if not _has_text(message):
            return False

        if should_ignore_group_message(message):
            return True

        if handle_unauthorized_message(message):
            return True

        if before_message != None:
            before_message(message)

        if forwarded_handler != None and _is_forwarded_message(message):
            if forwarded_handler(message):
                return True

        if dispatch_command(message):
            return True

        message = _strip_bot_mention(message)
        if fallback != None:
            fallback(message)
            return True

        return False

    def is_allowed_chat(chat_id):
        return chat_id in allowed_chats

    def should_ignore_group_message(message):
        if group_mode == "all" or not _is_group_chat(message):
            return False
        if group_mode == "commands_only":
            return not _is_command(message)
        if group_mode == "addressed_only":
            return not _is_command(message) and not _is_addressed_to_bot(message)
        fail("unknown group mode: {}".format(group_mode))

    def run_command(message, cmd, args):
        if cmd.require_args and args == "":
            tg.reply(message, command_usage_text(cmd))
            return
        cmd.action(message, args)

    def clear_unauthorized_commands(chat_id):
        key = "tgbot_cleared_cmds_%d" % chat_id
        if kvcache.get(key) != None:
            return
        set_commands_for_chat([], chat_id)
        kvcache.set(key, True)

    def handle_unauthorized_message(message):
        chat_id = tg.chat_id(message)
        if is_allowed_chat(chat_id):
            return False

        clear_unauthorized_commands(chat_id)

        parsed = _parse_command(message)
        if parsed != None and not parsed.is_for_this_bot:
            return True

        cmd = commands.get(parsed.name) if parsed != None else None
        if cmd != None and cmd.allow_unauthorized:
            text = unauthorized_command_texts.get(cmd.name)
            if text != None:
                tg.reply(message, text)
            else:
                run_command(message, cmd, parsed.args)
            return True

        if unauthorized_forward_to != None:
            tg.forward_message(unauthorized_forward_to, chat_id, tg.message_id(message))
            if unauthorized_forward_ack != "":
                tg.reply(message, unauthorized_forward_ack)
            print("forwarded message from %s" % chat_id)
            return True

        return True

    def dispatch_command(message):
        """Dispatches a leading Telegram command, if present."""
        parsed = _parse_command(message)
        if parsed == None:
            return False
        if not parsed.is_for_this_bot:
            return True

        cmd = commands.get(parsed.name)
        if cmd == None:
            tg.reply(message, unknown_command_text)
            return True

        run_command(message, cmd, parsed.args)
        return True

    def command_usage_text(cmd):
        if cmd.usage != "":
            return usage_text.format(cmd.usage)
        return empty_args_text

    def command_names():
        return sorted(commands)

    def set_commands(chats=None):
        """Publishes registered commands to each chat."""
        if chats == None:
            chats = allowed_chats

        names = command_names()
        for chat_id in chats:
            set_commands_for_chat(names, chat_id)

    def set_commands_for_chat(names, chat_id):
        """Publishes the given commands for a Telegram chat."""
        payload = [
            {
                "command": name.lstrip("/"),
                "description": commands[name].description,
            }
            for name in names
        ]
        tg.call(
            method="setMyCommands",
            args={
                "commands": payload,
                "scope": {
                    "type": "chat",
                    "chat_id": chat_id,
                },
            },
        )

    return module(
        "bot",
        command=command,
        command_names=command_names,
        dispatch_command=dispatch_command,
        handle=handle,
        handle_message=handle_message,
        is_allowed_chat=is_allowed_chat,
        set_commands=set_commands,
        set_commands_for_chat=set_commands_for_chat,
    )


def _command_entities(message):
    if "text" in message:
        return message.get("entities", [])
    if "caption" in message:
        return message.get("caption_entities", [])
    return []


def _parse_command_name(token):
    parts = token.split("@", 1)
    if len(parts) == 1:
        return parts[0], True
    return parts[0], parts[1].lower() == config.bot_username.lower()


def _parse_command(message):
    """Parses a leading Telegram bot_command entity from message."""
    entity = None
    for candidate in _command_entities(message):
        if candidate.get("type") == "bot_command" and candidate.get("offset") == 0:
            entity = candidate
            break
    if entity == None:
        return None

    msg_text = _text(message)
    end = entity["length"]
    name, is_for_this_bot = _parse_command_name(msg_text[:end])

    return struct(
        name=name,
        args=msg_text[end:].strip(),
        is_for_this_bot=is_for_this_bot,
    )


def _is_command(message):
    parsed = _parse_command(message)
    return parsed != None and parsed.is_for_this_bot


def _text_field(message):
    if "text" in message:
        return "text"
    if "caption" in message:
        return "caption"
    return ""


def _text(message):
    field = _text_field(message)
    if field == "":
        fail("message has no text or caption")
    return message[field]


def _has_text(message):
    return _text_field(message) != ""


def _is_group_chat(message):
    return message["chat"].get("type") in ("group", "supergroup")


def _is_forwarded_message(message):
    return (
        "forward_origin" in message
        or "forward_from" in message
        or "forward_from_chat" in message
        or "forward_sender_name" in message
    )


def _is_reply_to_bot(message):
    return (
        "reply_to_message" in message
        and "from" in message["reply_to_message"]
        and message["reply_to_message"]["from"]["id"] == config.bot_id
    )


def _is_username_char(ch):
    return (
        ("a" <= ch and ch <= "z")
        or ("A" <= ch and ch <= "Z")
        or ("0" <= ch and ch <= "9")
        or ch == "_"
    )


def _find_bot_mention(text, start=0):
    target = "@" + config.bot_username.lower()
    # Keep offsets in the original UTF-8 string: lowercasing can change its byte length.
    idx = text.find("@", start)
    for _ in range(len(text)):
        if idx == -1:
            return -1
        end = idx + len(target)
        if end <= len(text) and text[idx:end].lower() == target:
            prev_ok = idx == 0 or not _is_username_char(text[idx - 1])
            next_ok = end == len(text) or not _is_username_char(text[end])
            if prev_ok and next_ok:
                return idx
        idx = text.find("@", idx + 1)
    return -1


def _contains_bot_mention(message):
    if config.bot_username == "":
        return False
    field = _text_field(message)
    return field != "" and _find_bot_mention(message[field]) != -1


def _is_addressed_to_bot(message):
    return _is_reply_to_bot(message) or _contains_bot_mention(message)


def _strip_bot_mention(message):
    """Removes this bot's @mention from group message text in place."""
    if (
        config.bot_username == ""
        or "chat" not in message
        or not _is_group_chat(message)
    ):
        return message

    field = _text_field(message)
    if field == "":
        return message

    text = message[field]
    mention_len = len(config.bot_username) + 1
    out = ""
    pos = 0
    for _ in range(len(text)):
        idx = _find_bot_mention(text, pos)
        if idx == -1:
            out += text[pos:]
            break
        out += text[pos:idx]
        pos = idx + mention_len
    if pos > 0:
        message[field] = out.strip()
    return message


def _normalize_chat(chat):
    return {
        "id": chat["id"],
        "type": chat.get("type", ""),
        "title": chat.get("title", ""),
        "username": chat.get("username", ""),
        "display_name": _describe_chat(chat),
    }


def _normalize_user(user):
    return {
        "id": user["id"],
        "first_name": user.get("first_name", ""),
        "last_name": user.get("last_name", ""),
        "username": user.get("username", ""),
        "display_name": _describe_user(user),
    }


def _describe_chat(chat):
    if chat.get("title", "") != "":
        return chat["title"]
    return _describe_user(chat)


def _describe_user(user):
    parts = []
    if user.get("first_name", "") != "":
        parts.append(user["first_name"])
    if user.get("last_name", "") != "":
        parts.append(user["last_name"])
    if len(parts) > 0:
        return " ".join(parts)
    if user.get("username", "") != "":
        return "@" + user["username"]
    return "user {}".format(user["id"])


def _format_username(info):
    if info == None:
        return "no username"
    username = info.get("username", "")
    if username == "":
        return "no username"
    return "@" + username


tgbot = module(
    "tgbot",
    command_entities=_command_entities,
    contains_bot_mention=_contains_bot_mention,
    describe_chat=_describe_chat,
    describe_user=_describe_user,
    format_username=_format_username,
    has_text=_has_text,
    is_addressed_to_bot=_is_addressed_to_bot,
    is_command=_is_command,
    is_forwarded_message=_is_forwarded_message,
    is_group_chat=_is_group_chat,
    is_reply_to_bot=_is_reply_to_bot,
    new=_new,
    normalize_chat=_normalize_chat,
    normalize_user=_normalize_user,
    parse_command=_parse_command,
    strip_bot_mention=_strip_bot_mention,
    text=_text,
    text_field=_text_field,
)
