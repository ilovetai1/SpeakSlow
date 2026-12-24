#import "accelerator_darwin.h"

static NSNumber *layoutKey(NSString *key, UInt32 mods) {
  if (!key.length || key.length > 2)
    return nil;
  TISInputSourceRef source = TISCopyCurrentKeyboardLayoutInputSource();
  if (!source)
    return nil;
  CFDataRef data =
      TISGetInputSourceProperty(source, kTISPropertyUnicodeKeyLayoutData);
  NSNumber *result = nil;
  if (data) {
    const UCKeyboardLayout *layout = (const void *)CFDataGetBytePtr(data);
    // Prefer the unmodified character. v2's key editor can also save a
    // Shift/Option-transformed printable character (for example '!').
    UInt32 layers[] = {0, (mods & (shiftKey | optionKey)) >> 8};
    for (int layer = 0; layer < 2 && !result; layer++) {
      for (UInt16 code = 0; code < 128; code++) {
        UInt32 dead = 0;
        UniChar chars[8];
        UniCharCount count = 0;
        if (UCKeyTranslate(layout, code, kUCKeyActionDisplay, layers[layer],
                           LMGetKbdType(), kUCKeyTranslateNoDeadKeysMask, &dead,
                           8, &count, chars) == noErr &&
            count &&
            [[[NSString stringWithCharacters:chars length:count]
                uppercaseString] isEqual:key]) {
          result = @(code);
          break;
        }
      }
    }
  }
  CFRelease(source);
  return result;
}
BOOL SSCopyAccelerator(NSString *accelerator, UInt32 *code, UInt32 *mods) {
  NSString *value = [accelerator.uppercaseString
      stringByTrimmingCharactersInSet:NSCharacterSet
                                          .whitespaceAndNewlineCharacterSet];
  // Electron spells the literal plus key "Plus"; the v2 editor also emits "+".
  if ([value isEqual:@"+"] || [value hasSuffix:@"++"])
    value = [[value substringToIndex:value.length - 1]
        stringByAppendingString:@"PLUS"];
  NSArray *parts = [value componentsSeparatedByString:@"+"];
  NSDictionary *flags = @{
    @"COMMANDORCONTROL" : @(cmdKey),
    @"CMDORCTRL" : @(cmdKey),
    @"COMMAND" : @(cmdKey),
    @"CMD" : @(cmdKey),
    @"SUPER" : @(cmdKey),
    @"META" : @(cmdKey),
    @"CONTROL" : @(controlKey),
    @"CTRL" : @(controlKey),
    @"OPTION" : @(optionKey),
    @"ALT" : @(optionKey),
    @"SHIFT" : @(shiftKey)
  };
  UInt32 mask = 0;
  for (NSUInteger i = 0; i + 1 < parts.count; i++) {
    NSNumber *flag = flags[parts[i]];
    if (!flag || (mask & flag.unsignedIntValue))
      return NO;
    mask |= flag.unsignedIntValue;
  }
  NSString *key = parts.lastObject;
  // Leave Copy and Arc’s Copy URL to the foreground application.
  if (mask == (cmdKey | shiftKey) && [key isEqual:@"C"])
    return NO;
  if (mask == cmdKey &&
      [@[ @"C", @"V", @"X", @"A", @"Z", @"Y", @"S", @"W", @"Q" ]
          containsObject:key])
    return NO;
  if (!mask && ([key isEqual:@"ESCAPE"] || [key isEqual:@"ESC"]))
    return NO; // reserved during recording
  if (mask == optionKey && [key isEqual:@"F4"])
    return NO;
  NSDictionary *special = @{
    @"SPACE" : @(kVK_Space),
    @"ENTER" : @(kVK_Return),
    @"RETURN" : @(kVK_Return),
    @"TAB" : @(kVK_Tab),
    @"ESCAPE" : @(kVK_Escape),
    @"ESC" : @(kVK_Escape),
    @"BACKSPACE" : @(kVK_Delete),
    @"DELETE" : @(kVK_ForwardDelete),
    @"UP" : @(kVK_UpArrow),
    @"DOWN" : @(kVK_DownArrow),
    @"LEFT" : @(kVK_LeftArrow),
    @"RIGHT" : @(kVK_RightArrow),
    @"HOME" : @(kVK_Home),
    @"END" : @(kVK_End),
    @"PAGEUP" : @(kVK_PageUp),
    @"PAGEDOWN" : @(kVK_PageDown),
    @"F1" : @(kVK_F1),
    @"F2" : @(kVK_F2),
    @"F3" : @(kVK_F3),
    @"F4" : @(kVK_F4),
    @"F5" : @(kVK_F5),
    @"F6" : @(kVK_F6),
    @"F7" : @(kVK_F7),
    @"F8" : @(kVK_F8),
    @"F9" : @(kVK_F9),
    @"F10" : @(kVK_F10),
    @"F11" : @(kVK_F11),
    @"F12" : @(kVK_F12),
    @"F13" : @(kVK_F13),
    @"F14" : @(kVK_F14),
    @"F15" : @(kVK_F15),
    @"F16" : @(kVK_F16),
    @"F17" : @(kVK_F17),
    @"F18" : @(kVK_F18),
    @"F19" : @(kVK_F19),
    @"F20" : @(kVK_F20)
  };
  NSNumber *found =
      special[key] ?: layoutKey([key isEqual:@"PLUS"] ? @"+" : key, mask);
  if (!found)
    return NO;
  *code = found.unsignedIntValue;
  *mods = mask;
  return YES;
}
