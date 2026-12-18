# Jak to funguje uvnitř

Overpass, Nominatim a Valhalla drží každý vlastní kopii dat ve vlastní struktuře. GreenAPI má data jednou.

## 1. Segment: pořadí objektu je zároveň jeho poloha

Všechny objekty jsou seřazené podle Hilbertovy křivky, takže co je blízko v mapě, je blízko i na disku. Malé, střední a velké objekty mají oddělené vrstvy, aby dlouhá hranice nekazila malé výřezy. Nad bloky po 32 objektech stojí strom obdélníků. Výřez se tak převede na pár souvislých úseků čísel.

## 2. Jediný index

Tagy, slova z názvů a adres, ID i členství v relacích jsou jedna a tatáž struktura: seřazená komprimovaná posloupnost 64bitových čísel `otisk výrazu | pořadí objektu`. Protože pořadí odpovídá poloze, je dotaz „tag ve výřezu“ skok na jedno místo posloupnosti a krátké čtení. Více podmínek se protíná přeskakováním. Otisk může kolidovat, proto se každý nález ověří proti skutečným tagům.

Soubory se mapují do paměti, takže horká data drží systémová cache a zbytek zůstává na disku.

## 3. Živá vrstva

Minutová dávka se připíše do historie (stará i nová podoba objektu) a do malé vrstvy v paměti. Dotazy čtou obojí. Posun uzlu mění tvar cest, které v dávce nejsou. Najdou se prostorovým dotazem na starou polohu uzlu. Po nasbírání dost změn se segment a vrstva na pozadí sloučí jedním lineárním průchodem a aktualizace mezitím běží dál.

Z historie se skládá i `[date:]`: aktuální stav a k němu tehdejší podoba všeho, co se od té doby změnilo.

## 4. Trasy, které se opravují za chodu

Síť je rozřezaná pevnými řezy na buňky ve třech úrovních. U každé jsou předpočítané časy mezi jejími okraji (princip multi-level / customizable route planning). Hledání prochází skutečné silnice jen kolem začátku a konce, jinde skáče přes celé buňky.

Buňka je odvozená výhradně z cest, které ji protínají. Když se silnice změní, přepočítá se jen její buňka a nadřazené. Test ověřuje, že výsledek je stejný jako po stavbě od nuly a že každá trasa má stejný čas jako obyčejný Dijkstra.

Zákazy odbočení se řeší kopií křižovatky s menší nabídkou výjezdů.

## Známá omezení

- Zákaz odbočení přímo na hranici buňky nebo vedený přes cestu (`via` way) se ignoruje.
- Segment pojme 67 milionů objektů. Na Česko to stačí s rezervou, na planetu ne.
- Uzly bez tagů nemají v segmentu verzi a čas.
- Starší historie, než je spuštění serveru, se u jednotlivých objektů dotahuje z OSM API.
