package xiaozhi

import "strings"

// QuickAction is one button on the :8080 quick-action tab.
// ID is what the web UI sends. Intent is the cloud intent the engine already understands.
type QuickAction struct {
	ID     string
	Intent string
	Params map[string]string
}

// QuickActions is the allowlist for button tests. It follows the voice action catalogue,
// plus a few fixed timer lengths so a button can run without extra speech.
var QuickActions = []QuickAction{
	{ID: "hello", Intent: "intent_greeting_hello"},
	{ID: "good_morning", Intent: "intent_greeting_goodmorning"},
	{ID: "good_night", Intent: "intent_greeting_goodnight"},
	{ID: "goodbye", Intent: "intent_greeting_goodbye"},
	{ID: "good_robot", Intent: "intent_imperative_praise"},
	{ID: "bad_robot", Intent: "intent_imperative_abuse"},
	{ID: "love_you", Intent: "intent_imperative_love"},
	{ID: "come_here", Intent: "intent_imperative_come"},
	{ID: "look_at_me", Intent: "intent_imperative_lookatme"},
	{ID: "forward", Intent: "intent_imperative_forward"},
	{ID: "backup", Intent: "intent_imperative_backup"},
	{ID: "turn_left", Intent: "intent_imperative_turnleft"},
	{ID: "turn_right", Intent: "intent_imperative_turnright"},
	{ID: "turn_around", Intent: "intent_imperative_turnaround"},
	{ID: "explore", Intent: "intent_explore_start"},
	{ID: "go_home", Intent: "intent_system_charger"},
	{ID: "sleep", Intent: "intent_system_sleep"},
	{ID: "dance", Intent: "intent_imperative_dance"},
	{ID: "sing", Intent: "intent_imperative_sing"},
	{ID: "fistbump", Intent: "intent_play_fistbump"},
	{ID: "roll_cube", Intent: "intent_play_rollcube"},
	{ID: "pop_a_wheelie", Intent: "intent_play_popawheelie"},
	{ID: "pickup_cube", Intent: "intent_play_pickupcube"},
	{ID: "fetch_cube", Intent: "intent_imperative_fetchcube"},
	{ID: "find_cube", Intent: "intent_imperative_findcube"},
	{ID: "keepaway", Intent: "intent_play_keepaway"},
	{ID: "do_a_trick", Intent: "intent_play_anytrick"},
	{ID: "blackjack", Intent: "intent_play_blackjack"},
	{ID: "fireworks", Intent: "intent_seasonal_happynewyear"},
	{ID: "happy_holidays", Intent: "intent_seasonal_happyholidays"},
	{ID: "firetruck", Intent: "intent_play_firetruck"},
	{ID: "hands_up", Intent: "intent_play_hands_up"},
	{ID: "lion_dance", Intent: "intent_play_lion_dance"},
	{ID: "merry_christmas", Intent: "intent_play_merry_christmas"},
	{ID: "roll_dice", Intent: "intent_wally_roll_dice"},
	{ID: "flip_coin", Intent: "intent_wally_flip_coin"},
	{ID: "rock_paper_scissors", Intent: "intent_wally_rock_paper_scissors"},
	{ID: "high_five", Intent: "intent_wally_high_five"},
	{ID: "count_to_ten", Intent: "intent_wally_count_to_ten"},
	{ID: "magic_8_ball", Intent: "intent_wally_magic_8_ball"},
	{ID: "staring_contest", Intent: "intent_wally_staring_contest"},
	{ID: "play_dead", Intent: "intent_wally_play_dead"},
	{ID: "beatbox", Intent: "intent_wally_beatbox"},
	{ID: "laser", Intent: "intent_wally_laser"},
	{ID: "come_to_hand", Intent: "intent_wally_come_to_hand"},
	{ID: "hide_and_seek", Intent: "intent_wally_hide_and_seek"},
	{ID: "cheer", Intent: "intent_wally_cheer"},
	{ID: "birthday", Intent: "intent_wally_birthday"},
	{ID: "freeze", Intent: "intent_wally_freeze"},
	{ID: "kiss", Intent: "intent_wally_kiss"},
	{ID: "bless_you", Intent: "intent_wally_bless_you"},
	{ID: "boo", Intent: "intent_wally_boo"},
	{ID: "animal_dog", Intent: "intent_wally_animal_dog"},
	{ID: "animal_cat", Intent: "intent_wally_animal_cat"},
	{ID: "animal", Intent: "intent_wally_animal"},
	{ID: "workout", Intent: "intent_wally_workout"},
	{ID: "snack", Intent: "intent_wally_snack"},
	{ID: "goodnight_everyone", Intent: "intent_wally_goodnight_everyone"},
	{ID: "reminder_bell", Intent: "intent_wally_reminder_bell"},
	{ID: "wild_west", Intent: "intent_wally_wild_west"},
	{ID: "formula_one", Intent: "intent_wally_f1"},
	{ID: "how_bad", Intent: "intent_wally_how_bad"},
	{ID: "self_destruct", Intent: "intent_wally_selfdestruct"},
	{ID: "what_time", Intent: "intent_clock_time"},
	{ID: "how_old", Intent: "intent_character_age"},
	{ID: "my_name", Intent: "intent_names_ask"},
	{ID: "check_timer", Intent: "intent_clock_checktimer"},
	{ID: "timer_1m", Intent: "intent_clock_settimer_extend", Params: map[string]string{"timer_duration": "60"}},
	{ID: "timer_5m", Intent: "intent_clock_settimer_extend", Params: map[string]string{"timer_duration": "300"}},
	{ID: "take_photo", Intent: "intent_photo_take_extend", Params: map[string]string{"entity_photo_selfie": ""}},
	{ID: "volume_up", Intent: "intent_imperative_volumeup"},
	{ID: "volume_down", Intent: "intent_imperative_volumedown"},
	{ID: "shut_up", Intent: "intent_imperative_shutup"},
	{ID: "quiet", Intent: "intent_imperative_quiet"},
	{ID: "eye_teal", Intent: "intent_imperative_eyecolor_specific_extend", Params: map[string]string{"eye_color": "COLOR_TEAL"}},
	{ID: "eye_orange", Intent: "intent_imperative_eyecolor_specific_extend", Params: map[string]string{"eye_color": "COLOR_ORANGE"}},
	{ID: "eye_yellow", Intent: "intent_imperative_eyecolor_specific_extend", Params: map[string]string{"eye_color": "COLOR_YELLOW"}},
	{ID: "eye_green", Intent: "intent_imperative_eyecolor_specific_extend", Params: map[string]string{"eye_color": "COLOR_GREEN"}},
	{ID: "eye_blue", Intent: "intent_imperative_eyecolor_specific_extend", Params: map[string]string{"eye_color": "COLOR_BLUE"}},
	{ID: "eye_purple", Intent: "intent_imperative_eyecolor_specific_extend", Params: map[string]string{"eye_color": "COLOR_PURPLE"}},
	{ID: "eye_rainbow", Intent: "intent_imperative_eyecolor_specific_extend", Params: map[string]string{"eye_color": "COLOR_RAINBOW"}},
	{ID: "eye_next", Intent: "intent_imperative_eyecolor"},
}

// LookupQuickAction returns the cloud intent for a quick-action button id.
func LookupQuickAction(id string) (QuickAction, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, action := range QuickActions {
		if action.ID == id {
			return action, true
		}
	}
	return QuickAction{}, false
}
