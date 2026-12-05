//go:build darwin && cgo

#import <AppKit/AppKit.h>

extern void reimsApplicationMenuClicked(int token);

@interface ReimsMenuTarget : NSObject
- (void)invoke:(NSMenuItem *)sender;
@end

@implementation ReimsMenuTarget
- (void)invoke:(NSMenuItem *)sender {
    reimsApplicationMenuClicked((int)sender.tag);
}
@end

static ReimsMenuTarget *menuTarget;
static NSArray<NSMenuItem *> *managedItems;

static NSMenu *buildMenu(NSDictionary *group) {
    NSMenu *menu = [[[NSMenu alloc] initWithTitle:group[@"label"]] autorelease];
    menu.autoenablesItems = NO;
    for (NSDictionary *row in group[@"rows"]) {
        if (!row[@"label"]) {
            [menu addItem:[NSMenuItem separatorItem]];
            continue;
        }
        NSInteger token = [row[@"token"] integerValue];
        NSMenuItem *item = [[[NSMenuItem alloc] initWithTitle:row[@"label"]
                                                     action:token ? @selector(invoke:) : NULL
                                              keyEquivalent:row[@"key"] ?: @""] autorelease];
        item.keyEquivalentModifierMask = NSEventModifierFlagCommand;
        item.tag = token;
        item.target = menuTarget;
        item.enabled = token != 0;
        item.state = [row[@"checked"] boolValue] ? NSControlStateValueOn : NSControlStateValueOff;
        [menu addItem:item];
    }
    return menu;
}

static BOOL setMenuGroups(NSArray<NSDictionary *> *groups) {
    NSMenu *main = NSApp.mainMenu;
    if (!main || groups.count != 3) return NO;
    if (!menuTarget) menuTarget = [ReimsMenuTarget new];

    if (!managedItems || managedItems.firstObject.menu != main) {
        // Wails initializes App, Edit and Window. Keep their roles and insert
        // VM and View before Window, with Help at the trailing edge.
        NSMutableArray *items = [NSMutableArray arrayWithCapacity:3];
        NSInteger index = MAX(0, main.numberOfItems - 1);
        for (NSDictionary *group in groups) {
            [items addObject:[[[NSMenuItem alloc] initWithTitle:group[@"label"] action:NULL keyEquivalent:@""] autorelease]];
        }
        [main insertItem:items[0] atIndex:index];
        [main insertItem:items[1] atIndex:index + 1];
        [main addItem:items[2]];
        [managedItems release];
        managedItems = [items copy];
    }
    for (NSUInteger i = 0; i < groups.count; i++) {
        NSMenuItem *item = managedItems[i];
        item.title = groups[i][@"label"];
        item.submenu = buildMenu(groups[i]);
    }
    NSApp.helpMenu = managedItems.lastObject.submenu;
    return YES;
}

int reimsSyncApplicationMenu(const char *snapshot) {
    @autoreleasepool {
        NSData *data = [NSData dataWithBytes:snapshot length:strlen(snapshot)];
        NSArray *groups = [NSJSONSerialization JSONObjectWithData:data options:0 error:NULL];
        if (NSThread.isMainThread) return setMenuGroups(groups);
        __block BOOL updated = NO;
        dispatch_sync(dispatch_get_main_queue(), ^{ updated = setMenuGroups(groups); });
        return updated;
    }
}
